package md

import (
	"strings"
	"testing"
)

func TestRender(t *testing.T) {
	cases := map[string]string{
		"plain":                      "<p>plain</p>",
		"a\nb":                       "<p>a<br>\nb</p>",
		"**b** and *i* and `c`":      "<p><strong>b</strong> and <em>i</em> and <code>c</code></p>",
		"- one\n- two":               "<ul>\n<li>one</li>\n<li>two</li>\n</ul>",
		"1. one\n2) two":             "<ol>\n<li>one</li>\n<li>two</li>\n</ol>",
		"# Big\n## Mid\n### Small":   "<h3>Big</h3>\n<h4>Mid</h4>\n<h5>Small</h5>",
		"intro\n\n- a\n\nafter":      "<p>intro</p>\n<ul>\n<li>a</li>\n</ul>\n<p>after</p>",
		"`**not bold**`":             "<p><code>**not bold**</code></p>",
		"2 * 3 * 4":                  "<p>2 * 3 * 4</p>",
		"[x](https://e.com/a?b=1&c)": `<p><a href="https://e.com/a?b=1&amp;c" target="_blank" rel="noopener noreferrer">x</a></p>`,
	}
	for in, want := range cases {
		got := strings.TrimSpace(string(Render(in)))
		if got != want {
			t.Errorf("Render(%q)\n got  %q\n want %q", in, got, want)
		}
	}
}

// User text must never become markup.
func TestRenderEscapes(t *testing.T) {
	for _, in := range []string{
		`<script>alert(1)</script>`,
		`**<img src=x onerror=alert(1)>**`,
		`- <b onclick=x>`,
		`[a](javascript:alert(1))`,
		`[a](https://x" onmouseover="alert(1))`,
		"`<script>`",
		`# <iframe>`,
	} {
		out := string(Render(in))
		for _, bad := range []string{"<script", "<img", "<iframe", "<b ", `href="javascript`, `" onmouseover`} {
			if strings.Contains(out, bad) {
				t.Errorf("Render(%q) leaked %q: %s", in, bad, out)
			}
		}
	}
}
