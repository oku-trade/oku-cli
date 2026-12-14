package api

import (
	"context"

	accountv2 "github.com/oku-trade/oku-cli/pkg/gen/gfxcafe/oku/account/v2"
)

// Merkl calls an allowlisted MerklService method. Only GetUserRewards is
// vendored: it returns the proofs for Merkl reward claims.
func (c *Client) Merkl(ctx context.Context, method string, req, resp any, authed bool) error {
	h, ok := merklMethods[method]
	if !ok {
		return &Error{Code: "unimplemented", Message: "MerklService/" + method + " is not supported"}
	}
	return c.call(ctx, h, req, resp, authed, false)
}

var merklMethods = map[string]handler{
	"GetUserRewards": fundsRPC[accountv2.GetUserRewardsRequest, accountv2.GetUserRewardsResponse](func(f fundsClients) func(context.Context, *accountv2.GetUserRewardsRequest) (*accountv2.GetUserRewardsResponse, error) {
		return f.merkl.GetUserRewards
	}),
}
