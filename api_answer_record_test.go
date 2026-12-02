package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"kichat/internal/research"
)

// TestRecordDuckDuckGoAnswerWritesBothFiles pins the record a refusal leaves in the data directory:
// the one-screen summary and the reply page beside it, both owner-only, both replaced by the next
// answer — and no path reported before any check has been answered, so Settings does not offer a
// file that is not there.
func TestRecordDuckDuckGoAnswerWritesBothFiles(t *testing.T) {
	dir := t.TempDir()
	app := &App{dataDir: dir}

	if path := app.GetSearchChallengeRecord(); path != "" {
		t.Errorf("record path before any answer = %q, want empty", path)
	}

	app.recordDuckDuckGoAnswer(research.AnswerRecord{
		Query:   "Mietrecht",
		Status:  202,
		Summary: "status: 202 Accepted\nsquares: the same 9 squares came back\n",
		Reply:   []byte("<html>the reply</html>"),
	})
	path := app.GetSearchChallengeRecord()
	want := filepath.Join(dir, ddgAnswerRecordName)
	if path != want {
		t.Fatalf("record path = %q, want %q", path, want)
	}
	summary, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the record: %v", err)
	}
	if !strings.Contains(string(summary), "squares: the same 9 squares came back") {
		t.Errorf("the record does not say what it is for: %q", summary)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat the record: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("record mode = %o, want 600: it carries a reply", mode)
	}
	reply, err := os.ReadFile(filepath.Join(dir, ddgAnswerReplyName))
	if err != nil {
		t.Fatalf("read the reply: %v", err)
	}
	if string(reply) != "<html>the reply</html>" {
		t.Errorf("reply = %q, want the page the host sent", reply)
	}

	// The next answer replaces the pair rather than piling up: the one just refused is the one
	// being reported.
	app.recordDuckDuckGoAnswer(research.AnswerRecord{Query: "Mietrecht", Summary: "second\n",
		Reply: []byte("second reply")})
	summary, err = os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the second record: %v", err)
	}
	if string(summary) != "second\n" {
		t.Errorf("record = %q, want only the latest answer", summary)
	}
	reply, err = os.ReadFile(filepath.Join(dir, ddgAnswerReplyName))
	if err != nil {
		t.Fatalf("read the second reply: %v", err)
	}
	if string(reply) != "second reply" {
		t.Errorf("reply = %q, want only the latest answer's page", reply)
	}
}
