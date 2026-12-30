package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/github/internal/readtools"
)

var errDiscussionRead = errors.New("GitHub could not verify the review threads")

// Use the connector's authenticated read session even though GitHub
// transports GraphQL queries over POST. Recheck the account after every
// page and before projecting any comment into the result.
func (c *Connector) readDiscussions(ctx context.Context, args json.RawMessage, session *readSession, changed func() bool) (string, error) {
	available := true
	remainingBytes := 12 << 20
	read := func(ctx context.Context, query string, vars map[string]any, dest any) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if changed() {
			return ErrAccountChanged
		}
		if !available || c.ratesLow() {
			return errLowCheckQuota
		}
		body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
		if err != nil || !readOnlyGraphQL(body) {
			return errDiscussionRead
		}
		var response json.RawMessage
		status, headers, err := c.requestInSession(ctx, http.MethodPost, "/graphql", nil, body, &response, session)
		if changed() || errors.Is(err, ErrAccountChanged) {
			return ErrAccountChanged
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if status != http.StatusOK || err != nil || len(response) > 2<<20 || len(response) > remainingBytes {
			return errDiscussionRead
		}
		remainingBytes -= len(response)
		if left, e1 := strconv.ParseInt(headers.Get("X-RateLimit-Remaining"), 10, 32); e1 == nil {
			limit, e2 := strconv.ParseInt(headers.Get("X-RateLimit-Limit"), 10, 32)
			available = left > 0 && (e2 != nil || limit <= 0 || left*10 >= limit)
		}
		var envelope struct {
			Errors []json.RawMessage `json:"errors"`
			Data   json.RawMessage   `json:"data"`
		}
		if json.Unmarshal(response, &envelope) != nil || len(envelope.Errors) != 0 || len(envelope.Data) == 0 ||
			json.Unmarshal(envelope.Data, dest) != nil {
			return errDiscussionRead
		}
		return nil
	}
	clean := func(value string) string {
		if session.token != "" {
			value = strings.ReplaceAll(value, session.token, "[token]")
		}
		return Scrub(value)
	}
	return readtools.ReviewDiscussions(ctx, args, ValidRepo, read, clean)
}
