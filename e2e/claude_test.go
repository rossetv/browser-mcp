//go:build e2e

package e2e

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"browser-mcp/cmd/dev/samplesite"
)

// heard is every answer any Claude got, so that it can be searched.
var heard struct {
	sync.Mutex
	answers []string
}

func heardThePassword() string {
	heard.Lock()
	defer heard.Unlock()
	for _, answer := range heard.answers {
		if strings.Contains(answer, samplesite.Password) {
			return answer
		}
	}
	return ""
}

func hear(answer string) {
	heard.Lock()
	defer heard.Unlock()
	heard.answers = append(heard.answers, answer)
}

type args map[string]any

// claude is one conversation.
type claude struct{ session *sdk.ClientSession }

type asCookie struct{ who string }

func (a asCookie) RoundTrip(r *http.Request) (*http.Response, error) {
	if a.who != "" {
		r = r.Clone(r.Context())
		r.AddCookie(&http.Cookie{Name: "dev-as", Value: a.who})
	}
	return web.Transport.RoundTrip(r)
}

func connect(who string) (*sdk.ClientSession, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := sdk.NewClient(&sdk.Implementation{Name: "claude", Version: "1"}, nil)
	return client.Connect(ctx, &sdk.StreamableClientTransport{
		Endpoint: site + "/mcp", HTTPClient: &http.Client{Transport: asCookie{who}}, DisableStandaloneSSE: true, MaxRetries: -1,
	}, nil)
}

func newClaude(t *testing.T) *claude {
	t.Helper()
	var session *sdk.ClientSession
	until(t, "a connection to /mcp", func() bool {
		s, err := connect("")
		session = s
		return err == nil
	})
	t.Cleanup(func() { _ = session.Close() })
	return &claude{session}
}

// try calls a tool and gives all the text of the answer, and whether it was a refusal.
func (c *claude) try(tool string, a args) (text string, failed bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	res, err := c.session.CallTool(ctx, &sdk.CallToolParams{Name: tool, Arguments: map[string]any(a)})
	if err != nil {
		hear(err.Error())
		return err.Error(), true
	}
	var b strings.Builder
	for _, content := range res.Content {
		switch content := content.(type) {
		case *sdk.TextContent:
			b.WriteString(content.Text + "\n")
		case *sdk.ImageContent:
			b.WriteString("[a picture]\n")
		}
	}
	hear(b.String())
	return b.String(), res.IsError
}

// call is try for a tool that must work.
func (c *claude) call(t *testing.T, tool string, a args) string {
	t.Helper()
	text, failed := c.try(tool, a)
	if failed {
		t.Fatalf("%s: %s", tool, text)
	}
	return text
}

// refused is try for a tool that must not.
func (c *claude) refused(t *testing.T, tool string, a args) string {
	t.Helper()
	text, failed := c.try(tool, a)
	if !failed {
		t.Fatalf("%s was let through: %s", tool, text)
	}
	return text
}

var taskWord = regexp.MustCompile(`task word is "([^"]+)"`)

func taskOf(answer string) string {
	if m := taskWord.FindStringSubmatch(answer); m != nil {
		return m[1]
	}
	return ""
}

// open starts a task at an address and gives the task word and the page.
func (c *claude) open(t *testing.T, address string) (task, page string) {
	t.Helper()
	page = c.call(t, "open_page", args{"url": address})
	return taskOf(page), page
}

// openOnceUp is open for a browser that may still be starting. A refusal that holds one of these words
// ends the wait too, with no task.
func (c *claude) openOnceUp(t *testing.T, address string, refusals ...string) (task, answer string) {
	t.Helper()
	defer func() {
		if t.Failed() {
			t.Logf("the last answer: %s", answer)
		}
	}()
	until(t, "a browser that takes a page", func() bool {
		a := args{"url": address}
		if task != "" {
			a["task"] = task
		}
		var failed bool
		answer, failed = c.try("open_page", a)
		// A call that fails can have begun the task all the same: without its word the next is told it is busy.
		if word := taskOf(answer); word != "" {
			task = word
		}
		if !failed {
			return true
		}
		if slices.ContainsFunc(refusals, func(s string) bool { return strings.Contains(answer, s) }) {
			task = ""
			return true
		}
		return false
	})
	return task, answer
}

func (c *claude) finish(t *testing.T, task string) {
	t.Helper()
	c.call(t, "finish", args{"task": task})
}

var linkForm = regexp.MustCompile(`https://browser\.localhost:\d+/\?ask=\S+`)

// ask is askFor at Harbour Stays.
func (c *claude) ask(t *testing.T, task string) string {
	t.Helper()
	return c.askFor(t, task, samplesite.Host)
}

// askFor gives the link Claude would write in the chat.
func (c *claude) askFor(t *testing.T, task, site string) string {
	t.Helper()
	text := c.call(t, "ask_person", args{"task": task, "site": site})
	link := linkForm.FindString(text)
	if link == "" {
		t.Fatalf("no link: %s", text)
	}
	return link
}

// refOf finds the [n] of the thing with these words on the page.
func refOf(t *testing.T, page, words string) int {
	t.Helper()
	m := regexp.MustCompile(`\[(\d+)\] \w+ "` + regexp.QuoteMeta(words) + `"`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("nothing to act on is called %q:\n%s", words, page)
	}
	n := 0
	for _, c := range m[1] {
		n = 10*n + int(c-'0')
	}
	return n
}

func wants(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Fatalf("lacks %q:\n%s", part, text)
		}
	}
}

func lacks(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(text, part) {
			t.Fatalf("holds %q:\n%s", part, text)
		}
	}
}
