package db

import "testing"

func TestBuildFTSQuery(t *testing.T) {
	tests := []struct {
		in, want string
	}{
		{"", ""},
		{"  ", ""},
		{"neuro", `"neuro"*`},
		{"neuro plasticity", `"neuro"* "plasticity"*`},
		{"neuro*", `"neuro"*`},
		{"neuro**", `"neuro"*`},
		{"  neuro  plasticity  ", `"neuro"* "plasticity"*`},
		{"***", ""},
		{"join", `"join"*`},
		{"SQL basics", `"SQL"* "basics"*`},
		{"running", `"running"*`},
		{"c++", `"c++"*`},
		{"foo-bar", `"foo-bar"*`},
		{`a"b`, `"a""b"*`},
	}
	for _, tt := range tests {
		got := buildFTSQuery(tt.in)
		if got != tt.want {
			t.Errorf("buildFTSQuery(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestSearchSpecialCharacters(t *testing.T) {
	store := newTestStore(t)
	ws := seedWorkspace(t, store, "special")
	if _, err := ws.AddLesson(Lesson{Title: "C++ templates", Filename: "cpp.html", Summary: "foo-bar intro"}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"c++", "foo-bar"} {
		results, err := ws.SearchLessons(query)
		if err != nil {
			t.Fatalf("SearchLessons(%q): %v", query, err)
		}
		if len(results) == 0 {
			t.Errorf("SearchLessons(%q) returned no results", query)
		}
	}
}
