package briefops

import (
	"context"
	"errors"
)

type beforeDispatchError struct {
	cause  error
	reason string
}

func (e beforeDispatchError) Error() string { return e.cause.Error() }
func (e beforeDispatchError) Unwrap() error { return e.cause }

// BeforeDispatch marks an error that arose before the provider's message or
// group-creation call. Only this proof may become a safe retry outcome.
func BeforeDispatch(err error) error { return beforeDispatchError{cause: err} }

// BeforeDispatchReason is BeforeDispatch with a fixed reason code for the
// ledger. Only codes from allowedFailureReasons are accepted.
func BeforeDispatchReason(reason string, err error) error {
	return beforeDispatchError{cause: err, reason: reason}
}

// Provider is the one-write seam. Its implementation must not retry the
// message or group creation call. A returned envelope must be built from the
// exact provider acknowledgement and native identity.
type Provider interface {
	ReserveMessageID() string
	SendText(context.Context, Request, string) ([]byte, error)
	SendFile(context.Context, Request, string, func([]byte) error) ([]byte, error)
	CreateGroup(context.Context, Request) (string, []byte, error)
	SendReaction(context.Context, Request, string) ([]byte, error)
}

func Execute(ctx context.Context, ledger *Ledger, req Request, provider Provider) (Result, error) {
	if err := req.Validate(); err != nil {
		return Result{}, err
	}
	nativeID := ""
	if req.Kind != "create-group" {
		nativeID = provider.ReserveMessageID()
	}
	var result Result
	var err error
	if req.Kind == "file" {
		result, err = ledger.BeginUpload(req, nativeID)
	} else {
		result, err = ledger.Begin(req, nativeID)
	}
	if err != nil {
		return Result{}, err
	}
	// An existing started operation is reported as uncertain by Begin. Neither
	// it nor an acknowledgement ever reaches the provider seam again.
	if !result.Fresh {
		return result, nil
	}
	var envelope []byte
	if req.Kind == "create-group" {
		nativeID, envelope, err = provider.CreateGroup(ctx, req)
	} else if req.Kind == "file" {
		envelope, err = provider.SendFile(ctx, req, nativeID, func(fact []byte) error { return ledger.MarkStarted(req.OperationID, fact) })
	} else if req.Kind == "reaction" {
		envelope, err = provider.SendReaction(ctx, req, nativeID)
	} else {
		envelope, err = provider.SendText(ctx, req, nativeID)
	}
	if err != nil {
		var before beforeDispatchError
		if errors.As(err, &before) {
			reason := before.reason
			if reason == "" {
				reason = ReasonPreDispatchFailed
			}
			if recordErr := ledger.FailBeforeDispatchReason(req.OperationID, reason); recordErr != nil {
				return Result{}, recordErr
			}
		}
		return ledger.Status(req.OperationID)
	}
	if err := ledger.Acknowledge(req.OperationID, nativeID, envelope); err != nil {
		return Result{}, err
	}
	return ledger.Status(req.OperationID)
}
