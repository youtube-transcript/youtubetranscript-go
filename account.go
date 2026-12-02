package youtubetranscript

import (
	"context"
	"net/http"
)

// AccountService covers account information.
type AccountService struct{ c *Client }

// Usage returns the credit balance, today's free allowance and the limits
// (GET /v1/usage).
func (s *AccountService) Usage(ctx context.Context) (*Usage, error) {
	resp, err := s.c.do(ctx, &request{method: http.MethodGet, path: "/v1/usage", retry: true})
	if err != nil {
		return nil, err
	}
	var out Usage
	if err := decode(resp, &out); err != nil {
		return nil, err
	}
	out.Raw = resp.body
	return &out, nil
}
