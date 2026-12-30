package telegram

import (
	"strings"
	"testing"
)

func TestLetterHTMLMixed(t *testing.T) {
	got, err := LetterHTML([]LetterBlock{
		{Kind: "text", Text: "## Notes\n\n$x_1 < y$"},
		{Kind: "plain", Text: "H"}, {Kind: "sub", Text: "2"}, {Kind: "plain", Text: "O & x"},
		{Kind: "sup", Text: "2"}, {Kind: "plain", Text: " "}, {Kind: "mark", Text: "answer"},
		{Kind: "spoiler", Text: "<secret>\n**literal**"},
		{Kind: "emoji", ID: "5368324170671202286", Text: "👍"},
		{Kind: "quote", Text: "**Look**"},
		{Kind: "photo", Path: "private/a.jpg", Text: "**A** & <B>"},
		{Kind: "divider"},
		{Kind: "details", Title: "**Proof**", Text: "Hidden\n\n$$E = mc^2$$"},
		{Kind: "photo", Path: "private/b.jpg"},
		{Kind: "plain", Text: "End"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := `<h2>Notes</h2><p><tg-math>x_1 &lt; y</tg-math></p>` +
		`<p>H<sub>2</sub>O &amp; x<sup>2</sup> <mark>answer</mark>` +
		`<tg-spoiler>&lt;secret&gt;<br>**literal**</tg-spoiler>` +
		`<tg-emoji emoji-id="5368324170671202286">👍</tg-emoji></p>` +
		`<blockquote><p><b>Look</b></p></blockquote>` +
		`<figure><img src="tg://photo?id=p0"/><figcaption>**A** &amp; &lt;B&gt;</figcaption></figure><hr/>` +
		`<details><summary><b>Proof</b></summary><p>Hidden</p><tg-math-block>E = mc^2</tg-math-block></details>` +
		`<img src="tg://photo?id=p1"/><p>End</p>`
	if got != want {
		t.Fatalf("got %s, want %s", got, want)
	}
}

func TestLetterHTMLEscapesUntrustedContent(t *testing.T) {
	const injection = `</summary><tg-button>click</tg-button><img src="https://example.org/x"/>`
	got, err := LetterHTML([]LetterBlock{
		{Kind: "text", Text: injection},
		{Kind: "details", Title: injection, Text: injection},
		{Kind: "spoiler", Text: injection},
		{Kind: "photo", Path: injection, Text: injection},
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(got, "<img") != 1 || strings.Contains(got, "<tg-button") || strings.Count(got, "&lt;tg-button&gt;click") != 5 {
		t.Fatalf("unsafe markup or missing text: %s", got)
	}
}

func TestLetterHTMLRejectsInvalidContent(t *testing.T) {
	for _, b := range []LetterBlock{
		{}, {Kind: "html", Text: "<b>x</b>"}, {Kind: "divider"}, {Kind: "divider", Text: "lost"},
		{Kind: "plain", Text: " "}, {Kind: "text", Text: "\n"}, {Kind: "quote"}, {Kind: "spoiler"},
		{Kind: "text", Text: "a", Path: "x"}, {Kind: "plain", Text: "a", Title: "lost"},
		{Kind: "mark", Text: "a", ID: "1"}, {Kind: "details", Title: "only"}, {Kind: "details", Text: "only"},
		{Kind: "photo", Path: " ", Text: "only"}, {Kind: "emoji", Text: "👍"}, {Kind: "emoji", ID: "1"},
		{Kind: "emoji", Text: "👍", ID: `1"><img`}, {Kind: "emoji", Text: "👍", ID: "+1"},
		{Kind: "emoji", Text: "👍", ID: "0"}, {Kind: "emoji", Text: strings.Repeat("x", 17), ID: "1"},
	} {
		if got, err := LetterHTML([]LetterBlock{b}); err == nil || got != "" {
			t.Errorf("accepted %+v: %q", b, got)
		}
	}
	if _, err := LetterHTML(nil); err == nil {
		t.Error("accepted empty letter")
	}
}

func TestLetterHTMLLimits(t *testing.T) {
	var blocks []LetterBlock
	for range 10 {
		blocks = append(blocks, LetterBlock{Kind: "photo", Path: "x"})
	}
	if got, err := LetterHTML(blocks); err != nil || !strings.Contains(got, `tg://photo?id=p9`) {
		t.Fatalf("photo-only letter: %s, %v", got, err)
	}
	if _, err := LetterHTML(append(blocks, blocks[0])); err == nil {
		t.Error("accepted 11 photos")
	}
	for len(blocks) < 63 {
		blocks = append(blocks, LetterBlock{Kind: "divider"})
	}
	blocks = append(blocks, LetterBlock{Kind: "details", Title: "A", Text: strings.Repeat("水", 32767)})
	if got, err := LetterHTML(blocks); err != nil || strings.Count(got, "水") != 32767 {
		t.Fatalf("letter at limit was rejected or truncated: %v", err)
	}
	if _, err := LetterHTML(append(blocks, LetterBlock{Kind: "divider"})); err == nil {
		t.Error("accepted 65 blocks")
	}
	blocks[0].Text = "B"
	if _, err := LetterHTML(blocks); err == nil {
		t.Error("ignored photo caption or details title in character limit")
	}
}
