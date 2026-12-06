package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/openclaw/wacli/internal/app"
	"github.com/openclaw/wacli/internal/briefops"
	"github.com/openclaw/wacli/internal/lock"
	"github.com/openclaw/wacli/internal/store"
	"github.com/spf13/cobra"
)

const maxBriefInput = 1 << 20

type briefRecipientCheck struct {
	ProtocolVersion int    `json:"protocolVersion"`
	AccountJID      string `json:"accountJid"`
	StoreBinding    string `json:"storeBinding"`
	Phone           string `json:"phone"`
}

type briefLookup struct {
	ProtocolVersion int    `json:"protocolVersion"`
	OperationID     string `json:"operationId"`
	AccountJID      string `json:"accountJid"`
	StoreBinding    string `json:"storeBinding"`
}

func decodeBriefJSON(in io.Reader, dst any) error {
	limited := io.LimitReader(in, maxBriefInput+1)
	b, err := io.ReadAll(limited)
	if err != nil {
		return err
	}
	if len(b) > maxBriefInput {
		return fmt.Errorf("brief request too large")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid brief request: %w", err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("trailing brief request data")
	}
	return nil
}

func decodeBriefRequest(in io.Reader) (briefops.Request, error) {
	var req briefops.Request
	if err := decodeBriefJSON(in, &req); err != nil {
		return req, err
	}
	return req, req.ValidateReplay()
}

func writeBriefResult(out io.Writer, result any) error {
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	return enc.Encode(result)
}

// The status command holds no store lock. Only an unlocked existing helper
// lock proves that an uploading process has ended before native dispatch.
func settledBriefUpload(storeDir string, ledger *briefops.Ledger, lookup briefLookup) (briefops.Result, error) {
	// Probe first. If the writer releases the lock between a status read and
	// the probe, it could have dispatched, making an old uploading snapshot
	// look falsely safe. A no-owner observation precedes the fresh row read.
	held, _, err := lock.Probe(storeDir)
	if err != nil {
		return briefops.Result{}, err
	}
	result, err := ledger.StatusBound(lookup.OperationID, lookup.AccountJID, lookup.StoreBinding)
	if err != nil {
		return briefops.Result{}, err
	}
	if result.State == "uploading" && !held {
		result.State = "failed-before-dispatch"
		result.Reason = "upload-interrupted"
	}
	return result, nil
}

// briefFixedErrors are refusal codes that carry no identifiers and may cross
// the boundary as they are.
var briefFixedErrors = []error{briefops.ErrSendUnsettled, briefops.ErrStoreBindingMismatch}

// Cobra prints RunE errors verbatim. Provider, OS and SQLite errors may carry
// counterpart IDs or staged paths, so this boundary emits a fixed code only.
func safeBriefRun(run func(*cobra.Command, []string) error) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		if err := run(cmd, args); err != nil {
			for _, fixed := range briefFixedErrors {
				if errors.Is(err, fixed) {
					return fixed
				}
			}
			return errors.New("brief-operation-failed")
		}
		return nil
	}
}

// The CLI uses this seam after acquiring its store lock and connecting. Tests
// drive the same ledger/provider/output path with a synthetic WhatsApp client.
func briefExecuteWithProvider(ctx context.Context, ledger *briefops.Ledger, req briefops.Request, provider briefops.Provider, out io.Writer) error {
	if existing, err := ledger.LookupRequest(req); err == nil {
		return writeBriefResult(out, existing)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	result, err := briefops.Execute(ctx, ledger, req, provider)
	if err != nil {
		return err
	}
	return writeBriefResult(out, result)
}

type briefConnector interface {
	Connect(context.Context, bool, func(string)) error
	ConnectWithoutAvailablePresence(context.Context) error
}

// briefConnect keeps the base connect, with its initial available presence,
// for the text, file and create-group kinds. A reaction announces no presence.
func briefConnect(ctx context.Context, c briefConnector, kind string) error {
	if kind == "reaction" {
		return c.ConnectWithoutAvailablePresence(ctx)
	}
	return c.Connect(ctx, false, nil)
}

func newBriefCmd(flags *rootFlags) *cobra.Command {
	root := &cobra.Command{Use: "brief", Short: "Bounded Brief protocol", Args: cobra.NoArgs}
	root.AddCommand(&cobra.Command{Use: "recipient-check", Args: cobra.NoArgs, RunE: safeBriefRun(func(cmd *cobra.Command, _ []string) error {
		var req briefRecipientCheck
		if err := decodeBriefJSON(cmd.InOrStdin(), &req); err != nil {
			return err
		}
		if req.ProtocolVersion != 1 || req.AccountJID == "" || req.StoreBinding == "" || !regexp.MustCompile(`^[1-9][0-9]{5,14}$`).MatchString(req.Phone) {
			return fmt.Errorf("invalid recipient check")
		}
		ctx, cancel := withTimeout(cmd.Context(), flags)
		defer cancel()
		a, lk, err := newApp(ctx, flags, true, false)
		if err != nil {
			return err
		}
		defer closeApp(a, lk)
		if err := a.EnsureAuthed(ctx); err != nil {
			return err
		}
		if a.WA().LinkedJID() != req.AccountJID {
			return fmt.Errorf("linked account mismatch")
		}
		if err := a.Connect(ctx, false, nil); err != nil {
			return err
		}
		matches, err := a.WA().IsOnWhatsApp(ctx, []string{req.Phone})
		if err != nil {
			return err
		}
		if len(matches) != 1 || matches[0].Query != req.Phone {
			return fmt.Errorf("recipient verification inconclusive")
		}
		response := map[string]any{"protocolVersion": 1, "accountJid": req.AccountJID, "storeBinding": req.StoreBinding, "phone": req.Phone, "verified": matches[0].IsIn}
		if matches[0].IsIn {
			response["targetJid"] = matches[0].JID.String()
			if !matches[0].PhoneNumber.IsEmpty() {
				response["phoneJid"] = matches[0].PhoneNumber.String()
			}
		}
		return writeBriefResult(cmd.OutOrStdout(), response)
	})})
	root.AddCommand(&cobra.Command{Use: "execute", Args: cobra.NoArgs, RunE: safeBriefRun(func(cmd *cobra.Command, _ []string) error {
		if err := flags.requireWritable(); err != nil {
			return err
		}
		req, err := decodeBriefRequest(cmd.InOrStdin())
		if err != nil {
			return err
		}
		ctx, cancel := withTimeout(cmd.Context(), flags)
		defer cancel()
		a, lk, err := newApp(ctx, flags, true, false)
		if err != nil {
			return err
		}
		defer closeApp(a, lk)
		if err := a.EnsureAuthed(ctx); err != nil {
			return err
		}
		if a.WA().LinkedJID() != req.AccountJID {
			return fmt.Errorf("linked account mismatch")
		}
		ledger, err := briefops.Open(filepath.Join(a.StoreDir(), "wacli.db"))
		if err != nil {
			return err
		}
		defer ledger.Close()
		// A replay is checked before reconnecting so an acknowledged or uncertain
		// operation never performs an unnecessary provider action.
		if existing, err := ledger.LookupRequest(req); err == nil {
			// This command owns the exclusive store lock. A prior upload owner
			// has exited, so no native dispatch can still follow its upload.
			if existing.State == "uploading" {
				existing.State = "failed-before-dispatch"
				existing.Reason = "upload-interrupted"
			}
			return writeBriefResult(cmd.OutOrStdout(), existing)
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		// Old file requests may replay a receipt, but cannot start a new
		// operation without the accepted descriptor identity. Check before
		// connecting to the provider.
		if err := req.Validate(); err != nil {
			return err
		}
		if err := briefConnect(ctx, a, req.Kind); err != nil {
			return err
		}
		provider := briefProvider{wa: a.WA(), db: a.DB()}
		return briefExecuteWithProvider(ctx, ledger, req, &provider, cmd.OutOrStdout())
	})})
	root.AddCommand(&cobra.Command{Use: "operation-status", Args: cobra.NoArgs, RunE: safeBriefRun(func(cmd *cobra.Command, _ []string) error {
		var req briefLookup
		if err := decodeBriefJSON(cmd.InOrStdin(), &req); err != nil {
			return err
		}
		if req.ProtocolVersion != 1 || strings.TrimSpace(req.OperationID) == "" || strings.TrimSpace(req.AccountJID) == "" || strings.TrimSpace(req.StoreBinding) == "" {
			return fmt.Errorf("invalid operation lookup")
		}
		storeDir, err := resolveStoreDir(flags)
		if err != nil {
			return err
		}
		ledger, err := briefops.OpenReadOnly(filepath.Join(storeDir, "wacli.db"))
		if err != nil {
			return err
		}
		defer ledger.Close()
		result, err := settledBriefUpload(storeDir, ledger, req)
		if err != nil {
			return err
		}
		return writeBriefResult(cmd.OutOrStdout(), result)
	})})
	root.AddCommand(newBriefEraseMessageCmd(flags))
	return root
}

// The provider adapter lives beside the command so the generic ledger never
// opens session.db or depends on the legacy send flag parser.
type briefProvider struct {
	wa app.WAClient
	db *store.DB
}
