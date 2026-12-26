package reference

import (
	"strings"
	"testing"
)

func TestRenderTechnicalPage(t *testing.T) {
	const src = `<!doctype html><title> Notes &amp;  examples </title><style>ignore</style>
<header>ignore</header><main>
<nav>ignore</nav><script>ignore</script>
<h1>标题</h1><p>Read <a href="../docs/ref?q=test#section">details</a>.</p>
<pre><code class="language-python">def demo():
    if 1 &lt; 2:
        return True
</code></pre>
<table><tr><th>名称</th><th>值</th></tr><tr><td>X</td><td>9</td></tr></table>
</main><footer>ignore</footer>`
	const code = "def demo():\n    if 1 < 2:\n        return True"
	for _, format := range []string{"html", "text", "markdown"} {
		title, content, err := renderHTML(src, "https://example.org/man/files/intro", format)
		if err != nil || title != "Notes & examples" {
			t.Fatalf("%s: title=%q err=%v", format, title, err)
		}
		if format == "html" {
			if content != src {
				t.Fatal("raw HTML changed")
			}
			continue
		}
		if strings.Contains(content, "ignore") || !strings.Contains(content, code) {
			t.Fatalf("%s: %q", format, content)
		}
		if format == "text" {
			if !strings.Contains(content, "标题\nRead details.") || !strings.Contains(content, "名称\t值\nX\t9") {
				t.Errorf("text: %q", content)
			}
			continue
		}
		for _, want := range []string{"# 标题", "https://example.org/man/docs/ref?q=test#section", "```python", "| 名称 | 值 |", "| X | 9 |"} {
			if !strings.Contains(content, want) {
				t.Errorf("markdown lacks %q in %q", want, content)
			}
		}
	}
}

func TestRenderTableLimits(t *testing.T) {
	src := `<table><tr><th colspan="100000" rowspan="100000">header</th></tr><tr>` +
		strings.Repeat("<td>note</td>", 400) + "</tr>" + strings.Repeat("<tr><td>last</td></tr>", 200) + "</table>"
	_, content, err := renderHTML(src, "https://example.org", "markdown")
	if err != nil || len(content) > 20000 || !strings.Contains(content, "last") {
		t.Fatalf("table produced %d bytes, err=%v", len(content), err)
	}
}

func TestRenderArticleBaseURL(t *testing.T) {
	const src = `<base href="/docs/"><base href="/other/"><div hidden role="main">ignore</div>
<div>ignore</div><article><a href="intro">start</a></article>`
	_, content, err := renderHTML(src, "https://example.org/notes/", "markdown")
	if err != nil || content != "[start](https://example.org/docs/intro)" {
		t.Fatalf("content=%q err=%v", content, err)
	}
}
