package agentapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/xichan96/cortex/agentapi"
)

// ExampleNew mounts the HTTP surface on a plain ServeMux and performs one
// authenticated GET request. The store is a function-backed fake, so no
// database is involved.
func ExampleNew() {
	store := &agentapi.ConversationStoreFuncs{
		ListConversationsFn: func(context.Context, string) ([]*agentapi.Conversation, error) {
			return []*agentapi.Conversation{{
				ID:        "c1",
				UserID:    "u1",
				Title:     "Demo",
				CreatedAt: time.Unix(0, 0).UTC(),
				UpdatedAt: time.Unix(0, 0).UTC(),
			}}, nil
		},
	}
	handler, err := agentapi.New(agentapi.Options{
		Store: store,
		Authorize: agentapi.AuthorizerFunc(func(context.Context, *http.Request) (string, error) {
			return "u1", nil
		}),
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/conversations", nil))

	var envelope struct {
		Code int                     `json:"code"`
		Data []agentapi.Conversation `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Printf("status=%d code=%d count=%d title=%s\n",
		rec.Code, envelope.Code, len(envelope.Data), envelope.Data[0].Title)
	// Output: status=200 code=0 count=1 title=Demo
}
