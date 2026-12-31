package searchwords

import (
	"strings"
	"testing"
)

func TestParseAndMatch(t *testing.T) {
	tests := []struct {
		query, text string
		want        bool
	}{
		{"redis", "redirect", false}, {"redis", "redis", true},
		{"канал", "канал", true}, {"канал", "каналов", true},
		{"канал", "кандидат", false}, {"пакет", "пакость", false}, {"редис", "редирект", false},
		{"сертификат", "сертификата", true},
		{"плагины", "плагин", true}, {"плагины", "плагинов", true},
		{"builds", "build", true}, {"RCP-123", "RCP-123", true},
		{"RCP-123", "see:RCP-123", true}, {"s3", "see:s33", false},
		{"RCP-123", "RCP-1234", false}, {"20261231", "202612311", true},
		{"ab1cd", `ab"1cd`, true},
		{"caddy", "nginx!12;caddy", true},
		{"abcdef1", "abcdef123456", true}, {"abc123", "abc1234", false},
		{"плагины", "плагины", true}, {"елка", "ёлка", true},
		{"Go", "gopher", false}, {"Go", "go", true},
		{"учёт", "учет", true}, {"учет", "учёт", true},
	}
	for _, tc := range tests {
		t.Run(tc.query+"/"+tc.text, func(t *testing.T) {
			words := Parse(tc.query)
			if len(words) != 1 {
				t.Fatalf("words: %+v", words)
			}
			if got := Match(words, tc.text)[0]; got != tc.want {
				t.Fatalf("match %q in %q = %t", tc.query, tc.text, got)
			}
		})
	}
	if got := Parse("why this decision почему выбрали"); len(got) != 0 {
		t.Fatalf("service words: %+v", got)
	}
	if got := Parse("caddy/nginx"); len(got) != 2 || got[0].Text != "caddy" || got[1].Text != "nginx" {
		t.Fatalf("split: %+v", got)
	}
	if got := Parse("RCP-123 rcp-123"); len(got) != 1 {
		t.Fatalf("distinct: %+v", got)
	}
	if got := Parse("one two three four five six seven eight nine ten eleven twelve thirteen fourteen fifteen sixteen seventeen"); len(got) != 16 || got[15].Text != "sixteen" {
		t.Fatalf("16-word cap: %+v", got)
	}
	if got := Parse("учёт учет"); len(got) != 1 || got[0].Text != "учёт" {
		t.Fatalf("yo form: %+v", got)
	}
	if got := Parse("RCP-123")[0].Forms; len(got) != 1 || got[0].Prefix {
		t.Fatalf("key forms: %+v", got)
	}
	if got := Parse("abcdef1")[0].Forms; len(got) != 2 || !got[1].Prefix {
		t.Fatalf("sha forms: %+v", got)
	}
	if got := PostgreSQL(Parse("учёт")[0]); !strings.Contains(got, "учёт") || !strings.Contains(got, "учет") {
		t.Fatalf("pg yo forms: %s", got)
	}
}

func TestExpressionsQuoteInput(t *testing.T) {
	for _, query := range []string{`"quoted"`, `:*&|!()<->`, `back\\slash`, `NEAR`, `AND`, `"`, `group/project!12`, `v1.2`, `s3`, `a'b`, `x"y7`} {
		for _, w := range Parse(query) {
			pg, fts := PostgreSQL(w), FTS5(w)
			if pg == "" || fts == "" || !strings.Contains(pg, "'") || !strings.Contains(fts, `"`) {
				t.Fatalf("unquoted %q: %q %q", query, pg, fts)
			}
			if strings.Contains(fts, `"NEAR" OR`) && w.Text != "near" {
				t.Fatalf("operator leaked %q", fts)
			}
		}
	}
}
