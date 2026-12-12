package discord

import (
	"encoding/json"
	"testing"
)

func TestDecodeMessage(t *testing.T) {
	tests := []struct {
		name        string
		raw         string
		wantContent string
		wantRefID   string
	}{
		{
			name:        "ふつうのメッセージ",
			raw:         `{"id":"1","content":"hello","author":{"id":"u1","username":"naoki"},"components":[{"type":1,"components":[{"type":2,"style":1,"label":"ok","custom_id":"a"}]}]}`,
			wantContent: "hello",
		},
		{
			name:        "知らない種類のコンポーネントを含む",
			raw:         `{"id":"2","content":"with new component","author":{"id":"u1"},"components":[{"type":20,"id":1}]}`,
			wantContent: "with new component",
		},
		{
			name:        "知らない種類のコンポーネントが入れ子になっている",
			raw:         `{"id":"3","content":"nested","author":{"id":"u1"},"components":[{"type":1,"components":[{"type":20}]}]}`,
			wantContent: "nested",
		},
		{
			name:        "返信先のメッセージに知らない種類のコンポーネントがある",
			raw:         `{"id":"4","content":"reply","author":{"id":"u1"},"referenced_message":{"id":"9","content":"original","author":{"id":"u2"},"components":[{"type":20}]}}`,
			wantContent: "reply",
			wantRefID:   "9",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			message, err := decodeMessage(json.RawMessage(tt.raw))
			if err != nil {
				t.Fatalf("decodeMessage error = %v", err)
			}
			if message.Content != tt.wantContent {
				t.Errorf("content = %q, want %q", message.Content, tt.wantContent)
			}
			if message.Author == nil || message.Author.ID == "" {
				t.Errorf("author = %+v, want decoded", message.Author)
			}
			if tt.wantRefID != "" && (message.ReferencedMessage == nil || message.ReferencedMessage.ID != tt.wantRefID) {
				t.Errorf("referenced message = %+v, want id %s", message.ReferencedMessage, tt.wantRefID)
			}
		})
	}
}

func TestDecodeMessageKeepsKnownComponents(t *testing.T) {
	raw := `{"id":"1","content":"hello","author":{"id":"u1"},"components":[{"type":1,"components":[{"type":2,"style":1,"label":"ok","custom_id":"a"}]}]}`
	message, err := decodeMessage(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("decodeMessage error = %v", err)
	}
	if len(message.Components) != 1 {
		t.Errorf("components = %d, want 1", len(message.Components))
	}
}

func TestDecodeMessageReportsBrokenJSON(t *testing.T) {
	if _, err := decodeMessage(json.RawMessage(`{"id":1}`)); err == nil {
		t.Error("decodeMessage should fail when the message cannot be decoded even without components")
	}
}
