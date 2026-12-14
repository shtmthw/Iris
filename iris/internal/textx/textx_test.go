package textx

import "testing"

func TestStripHTML(t *testing.T) {
	cases := map[string]string{
		// Commons extmetadata samples
		`<a href="//commons.wikimedia.org/wiki/User:Foo" title="User:Foo">Foo</a>`:                   "Foo",
		`<div class="description en" lang="en"><span>Rice&nbsp;terraces</span> at <b>dawn</b></div>`: "Rice terraces at dawn",
		`<p>Line one</p><p>Line two</p>`:                                   "Line one Line two",
		`Unknown author<span style="display: none;">Unknown author</span>`: "Unknown author",
		`<bdi>Jane Doe</bdi><span hidden>Jane Doe</span>`:                  "Jane Doe",
		// Archive descriptions with links and scripts
		`Watch <a href="https://x">this</a><script>alert(1)</script><style>p{}</style> now &amp; later`: "Watch this now & later",
		"tab\there\x00\x07 and\nnewline":      "tab here and newline",
		"plain &lt;b&gt; text":                "plain <b> text",
		`<img src=x onerror=alert(1)>caption`: "caption",
		`unclosed <b>bold`:                    "unclosed bold",
		"":                                    "",
	}
	for in, want := range cases {
		if got := StripHTML(in); got != want {
			t.Errorf("StripHTML(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFirstLink(t *testing.T) {
	if got := FirstLink(`by <a href="//commons.wikimedia.org/wiki/User:Foo">Foo</a>`); got != "https://commons.wikimedia.org/wiki/User:Foo" {
		t.Fatal(got)
	}
	if got := FirstLink(`<a href="javascript:alert(1)">x</a>`); got != "" {
		t.Fatal(got)
	}
}

func TestCutAndAngles(t *testing.T) {
	if Cut("héllo", 2) != "hé" || Cut("ab", 5) != "ab" || Cut("x", 0) != "" {
		t.Fatal("Cut")
	}
	if NoAngles("</candidates>") != "‹/candidates›" {
		t.Fatal("NoAngles")
	}
}

func TestShortTitle(t *testing.T) {
	long := "An aerial view of a sprawling green rice paddy field in the heart of Bangladesh. The meticulously cultivated plots of land showcase the crop."
	for _, tc := range []struct{ in, want string }{
		{"Above the paddy fields", "Above the paddy fields"},
		{long, "An aerial view of a sprawling green rice paddy field in the heart of Bangladesh"},
		{"one two three four five six seven eight nine ten eleven", "one two three four five six…"},
	} {
		n := 100
		if tc.in[0] == 'o' {
			n = 30
		}
		if got := ShortTitle(tc.in, n); got != tc.want {
			t.Errorf("%q: got %q", tc.in, got)
		}
	}
}
