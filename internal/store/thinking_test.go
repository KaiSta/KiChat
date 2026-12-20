package store

import (
	"path/filepath"
	"testing"
)

func TestChatThinkingLevelRoundTrip(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "chat.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	chat := Chat{ID: "c1", Backend: "lmstudio", Model: "qwen", ThinkingLevel: "xhigh"}
	if err := st.CreateChat(chat); err != nil {
		t.Fatalf("CreateChat: %v", err)
	}
	got, err := st.GetChat("c1")
	if err != nil {
		t.Fatalf("GetChat: %v", err)
	}
	if got.ThinkingLevel != "xhigh" {
		t.Errorf("ThinkingLevel = %q, want xhigh", got.ThinkingLevel)
	}
	got.ThinkingLevel = "off"
	if err := st.UpdateChat(got); err != nil {
		t.Fatalf("UpdateChat: %v", err)
	}
	got, err = st.GetChat("c1")
	if err != nil {
		t.Fatal(err)
	}
	if got.ThinkingLevel != "off" {
		t.Errorf("ThinkingLevel after update = %q, want off", got.ThinkingLevel)
	}
	// A chat written before the column existed is the model default, not a level.
	if _, err := st.DB().Exec(`INSERT INTO chats(id,title,created_at,updated_at) VALUES('old','Old',0,0)`); err != nil {
		t.Fatal(err)
	}
	old, err := st.GetChat("old")
	if err != nil {
		t.Fatal(err)
	}
	if old.ThinkingLevel != "" {
		t.Errorf("old chat ThinkingLevel = %q, want empty", old.ThinkingLevel)
	}
}
