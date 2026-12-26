package secret

import "context"

// Experimental: TokenExchanger is experimental; its method set can change in
// a minor release until a consumer outside keel adopts it. It is the one
// boundary between keel and authentication and authorization middleware, for
// example an RFC 8693 token exchange.
//
// One implementation instance is bound to one issuer, one audience and one
// output token type; the implementation fixes them when it is constructed.
// keel ships no implementation.
//
// DHF-REQ: keel/requirement-229
type TokenExchanger interface {
	// ExchangeToken exchanges the subject token for a token of the bound
	// issuer, audience and token type.
	ExchangeToken(ctx context.Context, subject Value) (Value, error)
}
