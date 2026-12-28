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

function el(id) {
  return {
    id: id || '',
    innerHTML: '',
    textContent: '',
    className: '',
    disabled: false,
    children: [],
    querySelector: function() { return null; },
    querySelectorAll: function() { return []; },
    addEventListener: function() {},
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
  performance: {now: function() { return 0; }}
};

vm.runInNewContext(script, sandbox);
process.stdout.write(JSON.stringify({questionHTML: elements['question-area'].innerHTML}));
`

func TestQuizAttemptRendersOptionHTMLAsLiteralText(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed; skipping quiz-attempt DOM test")
	}

	payload := map[string]any{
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

	cmd := exec.Command(node, harnessPath, scriptPath, string(rawPayload))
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

	doc, err := goquery.NewDocumentFromReader(strings.NewReader(result.QuestionHTML))
	if err != nil {
		t.Fatalf("parse rendered question HTML: %v", err)
	}
	buttons := doc.Find(".option-btn")
	if buttons.Length() != 2 {
		t.Fatalf("rendered %d option buttons, want 2; html: %s", buttons.Length(), result.QuestionHTML)
	}
	option := buttons.Eq(0)
	if option.Find("b").Length() != 0 {
		t.Errorf("option <b>x<b> rendered a <b> element, want literal text; html: %s", result.QuestionHTML)
	}
	if got := option.Text(); !strings.Contains(got, "<b>x<b>") {
		t.Errorf("option text = %q, want literal <b>x<b>; html: %s", got, result.QuestionHTML)
	}
}
