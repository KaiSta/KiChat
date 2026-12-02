package research

import (
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/PuerkitoBio/goquery"
)

// AnswerRecord is one answer to DuckDuckGo's bot check and what the host made of it.
//
// It exists because a refusal is the one thing this app cannot see afterwards: the verdict arrives
// as another check, nothing about it is written down, and every diagnosis so far has been a reader
// describing what the dialog showed. The record is the same measurement the live capture makes,
// taken from the running app instead of from a test: the headers the answer really sent, the
// reply's status, the modal's own words, and whether the squares changed.
type AnswerRecord struct {
	Query string
	// Status is the status the answer itself was answered with, before a redirect was followed.
	Status int
	// Location is where the answer redirected, when it did.
	Location string
	// Summary is the one-screen record of the answer.
	Summary string
	// Reply is the reply page itself, so a refusal can be read rather than described.
	Reply []byte
}

// answerReply is what the answer itself was answered with, before any redirect was followed. It is
// kept beside the final page because the two say different things: a refusal can arrive as a 202
// with nothing to follow, and a page that was redirected to cannot say what the post was told.
type answerReply struct {
	Status     int
	StatusText string
	Location   string
}

// answerRecorder is where an answer is filed. Package-level for the same reason the pending check
// is: the chain rebuilds its providers whenever a setting is saved, and the window installs this
// once at start rather than into every provider that will ever exist.
var answerRecorder atomic.Pointer[func(AnswerRecord)]

// SetAnswerRecorder installs where an answer to the bot check is recorded. Nil — the default, and
// what the tests use — records nothing.
func SetAnswerRecorder(record func(AnswerRecord)) {
	if record == nil {
		answerRecorder.Store(nil)
		return
	}
	answerRecorder.Store(&record)
}

// recordAnswer hands an answer to the recorder, if one is installed.
func recordAnswer(record AnswerRecord) {
	if sink := answerRecorder.Load(); sink != nil {
		(*sink)(record)
	}
}

// answerDetail is everything the record says about one answer, gathered where the answer happens.
type answerDetail struct {
	challenge Challenge
	// head is the request text the client built, so the summary states the headers that went out
	// rather than the ones the code believed it sent.
	head    string
	posted  answerReply
	page    *http.Response
	reply   string
	next    Challenge
	nextOK  bool
	isCheck bool
}

// summary renders the record: what was sent, what came back, and what the reply says about the
// answer. It is plain text on purpose — it is read by a person, and pasted into a bug report.
func (d answerDetail) summary() string {
	lines := []string{
		"when: " + time.Now().UTC().Format(time.RFC3339),
		"query: " + d.challenge.Query,
		"request: POST " + d.challenge.Action,
	}
	for _, name := range []string{"Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode",
		"Sec-Fetch-Dest", "Accept-Language", "User-Agent"} {
		if value, ok := requestHeader(d.head, name); ok {
			lines = append(lines, "  "+name+": "+value)
		}
	}
	lines = append(lines,
		"status: "+d.posted.StatusText,
		"location: "+d.posted.Location,
	)
	if d.page != nil && d.page.Status != d.posted.StatusText {
		// A redirect was followed: the answer was told one thing and then shown another page.
		lines = append(lines, "page: "+d.page.Status)
	}
	if d.page != nil {
		lines = append(lines, "cookies: "+strings.Join(d.page.Header.Values("Set-Cookie"), " | "))
	}
	lines = append(lines,
		"modal: "+modalText(d.reply),
		"squares: "+d.squares(),
	)
	return strings.Join(lines, "\n") + "\n"
}

// squares is the sentence that separates a verdict from a refusal: the same squares mean the answer
// was never taken, different ones mean the host read the ticks and drew another puzzle.
func (d answerDetail) squares() string {
	switch {
	case !d.isCheck:
		return "the reply is not a check — the answer was handled as a page, not as an answer"
	case !d.nextOK:
		return "the reply is a check that could not be read — the reply page is beside this file"
	case sameTiles(d.challenge, d.next):
		return "the same " + itoa(len(d.next.Tiles)) + " squares came back — the answer was not taken"
	default:
		return "a different set of " + itoa(len(d.next.Tiles)) +
			" squares — the host read and judged the ticks"
	}
}

// itoa is a tiny local decimal conversion, so the record needs no formatting import.
func itoa(n int) string {
	if n <= 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

// requestHeader reads one header out of a rendered request head, so a record can state what the
// request carries rather than what the code believed it carried.
func requestHeader(head, name string) (string, bool) {
	for _, line := range strings.Split(head, "\r\n") {
		if value, ok := strings.CutPrefix(line, name+": "); ok {
			return value, true
		}
	}
	return "", false
}

// modalText is every word the check's modal says, in reading order. The record needs it because
// the instruction alone does not say whether an answer was refused.
func modalText(body string) string {
	doc, err := goquery.NewDocumentFromReader(strings.NewReader(body))
	if err != nil {
		return ""
	}
	var parts []string
	doc.Find(".anomaly-modal__title, .anomaly-modal__description, .anomaly-modal__instructions").
		Each(func(_ int, selection *goquery.Selection) {
			if text := cleanText(selection.Text()); text != "" {
				parts = append(parts, text)
			}
		})
	return strings.Join(parts, " / ")
}

// sameTiles reports whether two checks are the same puzzle: the squares are named by the hash of
// the picture they carry, so the same names are the same squares.
func sameTiles(a, b Challenge) bool {
	if len(a.Tiles) != len(b.Tiles) || len(a.Tiles) == 0 {
		return false
	}
	left := make([]string, 0, len(a.Tiles))
	for _, tile := range a.Tiles {
		left = append(left, tile.Name)
	}
	right := make([]string, 0, len(b.Tiles))
	for _, tile := range b.Tiles {
		right = append(right, tile.Name)
	}
	sort.Strings(left)
	sort.Strings(right)
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
