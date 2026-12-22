package topics

import (
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/memorybridge"
)

// tensionBriefRoutes is the owner-only, read-only card surface. It takes the
// space from the resolved logical conversation; an optional query binding may
// only agree with it. Every refusal is the same not-found answer.
func (c *Component) tensionBriefRoutes() {
	c.host.Handle("GET /api/v1/assistant/conversations/{id}/topics/items/{item_id}/tension-brief", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.OwnFullDevice(r) {
			WriteError(w, errConversationTopicsNotFound)
			return
		}
		ctx := c.host.WithRequestDeviceMemo(r.Context())
		resolved, err := c.conversationTopicsFromRequest(ctx, r.PathValue("id"))
		if err != nil {
			WriteError(w, err)
			return
		}
		if c.resolvedGuest(ctx, resolved) {
			WriteError(w, errConversationTopicsNotFound)
			return
		}

		query := r.URL.Query()
		var requestedSpace *string
		if values, present := query["space"]; present {
			if len(values) != 1 {
				WriteError(w, errConversationTopicsNotFound)
				return
			}
			value := values[0]
			requestedSpace = &value
		}
		grant, err := memorybridge.AuthorizeRead(requestedSpace, resolved.Key.Space, resolved.Key.LogicalConversationID, true, true, false)
		if err != nil {
			WriteError(w, errConversationTopicsNotFound)
			return
		}

		snapshot, err := resolved.Store.AssistantConversationTopics(ctx, resolved.Key)
		if err != nil {
			WriteError(w, errors.Join(ErrUnavailable, err))
			return
		}
		if snapshot == nil {
			WriteError(w, errConversationTopicsNotFound)
			return
		}
		title := ""
		found := false
		for _, topic := range snapshot.Topics {
			if topic.ID != r.PathValue("item_id") {
				continue
			}
			if topic.DeletedAt != nil {
				WriteError(w, errConversationTopicsNotFound)
				return
			}
			title = topic.Title
			found = true
			break
		}
		if !found {
			WriteError(w, errConversationTopicsNotFound)
			return
		}

		fork := ""
		if values, present := query["fork"]; present {
			if len(values) != 1 {
				WriteError(w, errors.New("invalid fork"))
				return
			}
			fork = values[0]
		}
		if strings.TrimSpace(fork) == "" {
			fork = title
		}
		if c.bridge == nil {
			apierr.WriteJSON(w, map[string]any{"capability": memorybridge.BriefDisabled})
			return
		}
		result, status, err := c.bridge.Brief(ctx, grant, fork)
		if err != nil {
			if errors.Is(err, memorybridge.ErrSpaceDenied) {
				WriteError(w, errConversationTopicsNotFound)
				return
			}
			WriteError(w, err)
			return
		}
		response := map[string]any{"capability": status}
		if status == memorybridge.BriefOK {
			response["brief"] = result
		}
		apierr.WriteJSON(w, response)
	})
}
