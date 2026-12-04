package main

import "testing"

func TestLocalizePRHrefs(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"main page", `<a href="https://github.com/o/r/pull/12">x</a>`, `<a href="/gh/o/r/pull/12">x</a>`},
		{"trailing slash", `<a href="https://github.com/o/r/pull/12/">x</a>`, `<a href="/gh/o/r/pull/12">x</a>`},
		{"discussion fragment", `<a href="https://github.com/o/r/pull/12/discussion#foo">x</a>`, `<a href="https://github.com/o/r/pull/12/discussion#foo">x</a>`},
		{"comment fragment", `<a href="https://github.com/o/r/pull/12#issuecomment-1">x</a>`, `<a href="https://github.com/o/r/pull/12#issuecomment-1">x</a>`},
		{"files tab", `<a href="https://github.com/o/r/pull/12/files">x</a>`, `<a href="https://github.com/o/r/pull/12/files">x</a>`},
		{"query", `<a href="https://github.com/o/r/pull/12?w=1">x</a>`, `<a href="https://github.com/o/r/pull/12?w=1">x</a>`},
		{"link text kept", `<a href="https://github.com/o/r/pull/12">https://github.com/o/r/pull/12</a>`, `<a href="/gh/o/r/pull/12">https://github.com/o/r/pull/12</a>`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(localizeGitHubHTML(tt.in, "")); got != tt.want {
				t.Errorf("localizeGitHubHTML:\n got %s\nwant %s", got, tt.want)
			}
			if got := string(localizeHTML(tt.in, "https://jira.example")); got != tt.want {
				t.Errorf("localizeHTML:\n got %s\nwant %s", got, tt.want)
			}
		})
	}
}

func TestResolveQuery(t *testing.T) {
	s := &server{project: "RECSECO", prMin: 20000}
	tests := []struct{ in, want string }{
		{"https://github.com/o/r/pull/12", "/gh/o/r/pull/12"},
		{"https://github.com/o/r/pull/12/", "/gh/o/r/pull/12"},
		{"https://github.com/o/r/pull/12/discussion#foo", "https://github.com/o/r/pull/12/discussion#foo"},
		{"https://github.com/o/r/pull/12/files", "https://github.com/o/r/pull/12/files"},
		{"https://github.com/o/r/issues/3", "https://github.com/o/r/issues/3"},
		{"4867", "/RECSECO-4867"},
		{"20000", "/pull/20000"},
		{"#4867", "/pull/4867"},
		{"recseco-1", "/RECSECO-1"},
		{"https://ziprecruiter.atlassian.net/browse/GOLD-352", "/GOLD-352"},
	}
	for _, tt := range tests {
		if got := s.resolveQuery(tt.in); got != tt.want {
			t.Errorf("resolveQuery(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
