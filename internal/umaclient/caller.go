package umaclient

import "context"

// Caller is the common encrypted RPC interface implemented by both the Global
// (EN) Client and the Japan (JP) JPClient.
type Caller interface {
	CallInto(ctx context.Context, function string, payload any, dst any, reqOpts ...RequestOption) error
}

var (
	_ Caller = (*Client)(nil)
	_ Caller = (*JPClient)(nil)
)
