package render

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/PuerkitoBio/goquery"
)

const quizAttemptHarness = `
const fs = require('fs');
const vm = require('vm');
const script = fs.readFileSync(process.argv[2], 'utf8');
const payload = JSON.parse(process.argv[3]);
const complete = process.argv[4] === 'complete';

function el(id) {
  return {
    id: id || '',
    innerHTML: '',
    textContent: '',
    className: '',
    disabled: false,
    children: [],
    listeners: {},
    querySelector: function() { return null; },
    querySelectorAll: function() { return []; },
    addEventListener: function(type, fn) {
      if (!this.listeners[type]) this.listeners[type] = [];
      this.listeners[type].push(fn);
    },
    appendChild: function(child) { this.children.push(child); }
  };
}

const elements = {
  'attempt-data': Object.assign(el('attempt-data'), {textContent: JSON.stringify(payload)}),
  'question-area': el('question-area'),
  'attempt-actions': el('attempt-actions'),
  'attempt-dots': el('attempt-dots'),
  'score-line': el('score-line')
};

const sandbox = {
  document: {
    getElementById: function(id) { return elements[id] || null; },
    querySelectorAll: function() { return []; },
    createElement: function(tag) { return el(tag); }
  },
  window: {},
  performance: {now: function() { return 0; }},
  fetch: function() {
    return Promise.resolve({ok: true, json: function() { return Promise.resolve({}); }});
  }
};

vm.runInNewContext(script, sandbox);

Promise.resolve().then(async function() {
  if (complete) {
    const button = elements['attempt-actions'].children[0];
    button.listeners.click[0]();
    await new Promise(function(resolve) { setImmediate(resolve); });
  }
  process.stdout.write(JSON.stringify({questionHTML: elements['question-area'].innerHTML}));
});
`

func runQuizAttempt(t *testing.T, payload map[string]any, complete bool) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping quiz-attempt DOM test")
	}

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "quiz-attempt.js")
	if err := os.WriteFile(scriptPath, []byte(quizAttemptJS), 0644); err != nil {
		t.Fatalf("write script: %v", err)
	}
	harnessPath := filepath.Join(dir, "harness.js")
	if err := os.WriteFile(harnessPath, []byte(quizAttemptHarness), 0644); err != nil {
		t.Fatalf("write harness: %v", err)
	}

	args := []string{harnessPath, scriptPath, string(rawPayload)}
	if complete {
		args = append(args, "complete")
	}
	cmd := exec.Command(node, args...)
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("run quiz-attempt harness: %v\n%s", err, exitErr.Stderr)
		}
		t.Fatalf("run quiz-attempt harness: %v", err)
	}

	var result struct {
		QuestionHTML string `json:"questionHTML"`
	}
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatalf("decode harness output: %v\n%s", err, out)
	}
	return result.QuestionHTML
}

func TestQuizAttemptRendersOptionHTMLAsLiteralText(t *testing.T) {
	html := runQuizAttempt(t, map[string]any{
		"attemptId": 1,
		"quizSlug":  "html-escape",
		"workspace": "alpha",
		"answered":  map[string]any{},
		"questions": []map[string]any{{
			"id":      1,
			"title":   "Pick one",
			"mode":    "choice",
			"options": []string{"<b>x<b>", "plain"},
		}},
	}, false)

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("parse rendered question HTML: %v", err)
	}
	buttons := doc.Find(".option-btn")
	if buttons.Length() != 2 {
		t.Fatalf("rendered %d option buttons, want 2; html: %s", buttons.Length(), html)
	}
	option := buttons.Eq(0)
	if option.Find("b").Length() != 0 {
		t.Errorf("option <b>x<b> rendered a <b> element, want literal text; html: %s", html)
	}
	if got := option.Text(); !strings.Contains(got, "<b>x<b>") {
		t.Errorf("option text = %q, want literal <b>x<b>; html: %s", got, html)
	}
}

func TestQuizCompletionLinksEncodeWorkspacePath(t *testing.T) {
	html := runQuizAttempt(t, map[string]any{
		"attemptId": 7,
		"quizSlug":  "html-escape",
		"workspace": "C# ? % basics",
		"answered": map[string]any{
			"1": map[string]any{"selected": 0, "correctIndex": 0, "isCorrect": true},
		},
		"questions": []map[string]any{{
			"id":      1,
			"title":   "Pick one",
			"mode":    "choice",
			"options": []string{"yes", "no"},
		}},
	}, true)

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(html))
	if err != nil {
		t.Fatalf("parse completion HTML: %v", err)
	}
	links := []struct {
		text string
		want string
	}{
		{"Review answers", "/workspace/C%23%20%3F%20%25%20basics/quiz/html-escape/review/7"},
		{"Back to quizzes", "/workspace/C%23%20%3F%20%25%20basics/quizzes"},
	}
	for _, link := range links {
		anchor := doc.Find("a").FilterFunction(func(_ int, s *goquery.Selection) bool {
			return strings.TrimSpace(s.Text()) == link.text
		})
		if anchor.Length() != 1 {
			t.Errorf("found %d %q links, want 1; html: %s", anchor.Length(), link.text, html)
			continue
		}
		if got, _ := anchor.Attr("href"); got != link.want {
			t.Errorf("%q href = %q, want %q", link.text, got, link.want)
		}
	}
}
