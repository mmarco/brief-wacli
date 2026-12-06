package briefops

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Request is intentionally independent of the legacy send command's flags.
// AuthorizationID is consumed once and is excluded from the immutable payload digest.
type Request struct {
	ProtocolVersion int      `json:"protocolVersion"`
	OperationID     string   `json:"operationId"`
	AuthorizationID string   `json:"authorizationId"`
	RequestDigest   string   `json:"requestDigest,omitempty"`
	AccountJID      string   `json:"accountJid"`
	StoreBinding    string   `json:"storeBinding"`
	Kind            string   `json:"kind"`
	TargetJID       string   `json:"targetJid,omitempty"`
	Text            string   `json:"text,omitempty"`
	Mentions        []string `json:"mentions,omitempty"`
	Quote           *Quote   `json:"quote,omitempty"`
	File            *File    `json:"file,omitempty"`
	Group           *Group   `json:"group,omitempty"`
}

type Quote struct {
	MessageID string `json:"messageId"`
	SenderJID string `json:"senderJid"`
	ChatJID   string `json:"chatJid"`
}

type File struct {
	Path           string              `json:"path"`
	SHA256         string              `json:"sha256"`
	Size           int64               `json:"size"`
	Name           string              `json:"name"`
	MIME           string              `json:"mime"`
	Presentation   string              `json:"presentation"`
	ExpectedDevice *FileIdentityNumber `json:"expectedDevice,omitempty"`
	ExpectedInode  *FileIdentityNumber `json:"expectedInode,omitempty"`
}

type Group struct {
	Name    string   `json:"name"`
	Members []string `json:"members"`
}

type Result struct {
	OperationID   string          `json:"operationId"`
	State         string          `json:"state"`
	RequestDigest string          `json:"requestDigest"`
	NativeID      string          `json:"nativeId,omitempty"`
	Envelope      json.RawMessage `json:"envelope,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	Fresh         bool            `json:"-"`
}

func (r Request) Validate() error { return r.validate(true) }

// ValidateReplay permits the old file shape only while locating an already
// recorded operation. Execute always calls Validate before a fresh dispatch.
func (r Request) ValidateReplay() error { return r.validate(false) }

func (r Request) validate(requireFileIdentity bool) error {
	if r.ProtocolVersion != 1 {
		return fmt.Errorf("unsupported brief protocol version")
	}
	for _, v := range []string{r.OperationID, r.AuthorizationID, r.AccountJID, r.StoreBinding} {
		if strings.TrimSpace(v) == "" || len(v) > 256 {
			return fmt.Errorf("missing or oversized operation binding")
		}
	}
	if len(r.Text) > 64*1024 {
		return fmt.Errorf("text exceeds limit")
	}
	if !utf8.ValidString(r.Text) {
		return fmt.Errorf("invalid text encoding")
	}
	switch r.Kind {
	case "text":
		if r.TargetJID == "" || r.Text == "" || r.File != nil || r.Group != nil {
			return fmt.Errorf("invalid text operation")
		}
	case "file":
		if r.TargetJID == "" || r.File == nil || r.Group != nil || r.Text != "" || len(r.Mentions) != 0 {
			return fmt.Errorf("invalid file operation")
		}
		if !filepath.IsAbs(r.File.Path) || len(r.File.Path) > 4096 || r.File.Size < 0 || r.File.Size > 100*1024*1024 || len(r.File.Name) == 0 || len(r.File.Name) > 255 || invalidName(r.File.Name) || len(r.File.MIME) == 0 || len(r.File.MIME) > 255 || !strings.Contains(r.File.MIME, "/") {
			return fmt.Errorf("invalid file fields")
		}
		if b, err := hex.DecodeString(r.File.SHA256); err != nil || len(b) != 32 {
			return fmt.Errorf("invalid file digest")
		}
		device, inode := r.File.ExpectedDevice, r.File.ExpectedInode
		if (device == nil) != (inode == nil) || (requireFileIdentity && device == nil) {
			return fmt.Errorf("missing file identity")
		}
		if device != nil && !validFileIdentityNumbers(*device, *inode) {
			return fmt.Errorf("invalid file identity")
		}
		switch r.File.Presentation {
		case "image", "video", "audio", "document":
		default:
			return fmt.Errorf("unsupported file presentation")
		}
	case "create-group":
		if r.Group == nil || r.TargetJID != "" || r.Text != "" || r.File != nil || r.Quote != nil || len(r.Mentions) != 0 {
			return fmt.Errorf("invalid group operation")
		}
		if len(r.Group.Name) == 0 || len(r.Group.Name) > 256 || invalidName(r.Group.Name) || len(r.Group.Members) == 0 || len(r.Group.Members) > 256 {
			return fmt.Errorf("invalid group fields")
		}
		seen := make(map[string]bool, len(r.Group.Members))
		for _, member := range r.Group.Members {
			if member == "" || len(member) > 256 || seen[member] {
				return fmt.Errorf("invalid group member")
			}
			seen[member] = true
		}
	default:
		return fmt.Errorf("unsupported brief operation kind")
	}
	if len(r.Mentions) > 32 {
		return fmt.Errorf("too many mentions")
	}
	for _, mention := range r.Mentions {
		if mention == "" || len(mention) > 256 {
			return fmt.Errorf("invalid mention")
		}
	}
	if r.Quote != nil && (r.Quote.MessageID == "" || len(r.Quote.MessageID) > 256 || r.Quote.SenderJID == "" || len(r.Quote.SenderJID) > 256 || r.Quote.ChatJID != r.TargetJID) {
		return fmt.Errorf("invalid quote")
	}
	if r.RequestDigest != "" {
		actual, err := r.Digest()
		if err != nil {
			return err
		}
		if actual != r.RequestDigest {
			return fmt.Errorf("request digest mismatch")
		}
	}
	return nil
}

func invalidName(s string) bool {
	if !utf8.ValidString(s) || strings.ContainsAny(s, "/\\") {
		return true
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func (r Request) Digest() (string, error) {
	// Field order and encoding/json escaping are the wire canonicalization.
	// In particular HTML characters and U+2028/U+2029 are escaped, omitted
	// optional fields are absent, and authorization is not part of the payload.
	payload := struct {
		ProtocolVersion int      `json:"protocolVersion"`
		OperationID     string   `json:"operationId"`
		AccountJID      string   `json:"accountJid"`
		StoreBinding    string   `json:"storeBinding"`
		Kind            string   `json:"kind"`
		TargetJID       string   `json:"targetJid,omitempty"`
		Text            string   `json:"text,omitempty"`
		Mentions        []string `json:"mentions,omitempty"`
		Quote           *Quote   `json:"quote,omitempty"`
		File            *File    `json:"file,omitempty"`
		Group           *Group   `json:"group,omitempty"`
	}{r.ProtocolVersion, r.OperationID, r.AccountJID, r.StoreBinding, r.Kind, r.TargetJID, r.Text, r.Mentions, r.Quote, r.File, r.Group}
	b, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:]), nil
}
