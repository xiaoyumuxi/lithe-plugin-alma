package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func decodeLines(t *testing.T, data []byte) (header, []record) {
	t.Helper()
	text, ok := strings.CutSuffix(string(data), "\n")
	if !ok {
		t.Fatal("a file must end with a line end")
	}
	lines := strings.Split(text, "\n")
	var h header
	if err := json.Unmarshal([]byte(lines[0]), &h); err != nil {
		t.Fatal(err)
	}
	var found []record
	for _, line := range lines[1:] {
		var r record
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatal(err)
		}
		found = append(found, r)
	}
	return h, found
}

func TestParseMessageKeepsWhatWasSaidAndNamesTools(t *testing.T) {
	lines := parseMessage("m1", 5, []byte(`{"role":"assistant","parts":[
		{"type":"step-start"},{"type":"reasoning","text":"SECRET-THOUGHT"},{"type":"text","text":"Looking."},
		{"type":"tool-Bash","toolCallId":"c","state":"output-error","input":{"command":"ls","description":"List\nfiles"},"output":"SECRET-OUTPUT"},
		{"type":"tool-git status","toolName":"git status","input":{},"output":[1]},
		{"type":"text","text":"Done."},{"type":"text","text":"  "}]}`))
	var got []record
	for _, line := range lines {
		if strings.Contains(string(line.line), "SECRET") {
			t.Fatalf("kept %s", line.line)
		}
		var r record
		if err := json.Unmarshal(line.line, &r); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if len(got) != 4 || got[0].Text != "Looking." || got[1].Text != "List files" || !got[1].Failed || got[1].Kind != "execute" ||
		got[2].Text != "git status" || got[2].Name != "" || got[3].Text != "Done." || got[3].Time != 5 {
		t.Fatalf("%+v", got)
	}
	if lines[0].weight != narration || lines[1].weight != tool || lines[3].weight != answer {
		t.Fatal("wrong weights")
	}
}

func TestParseMessageOfTheUser(t *testing.T) {
	lines := parseMessage("m", 1, []byte(`{"role":"user","parts":[{"type":"text","text":"<system-reminder>\nx</system-reminder>\n你好"},{"type":"file","filename":"a.png","url":"http://localhost"}]}`))
	if len(lines) != 2 || !strings.Contains(string(lines[0].line), `"text":"你好"`) || !strings.Contains(string(lines[1].line), "[a.png]") || lines[0].weight != answer {
		t.Fatalf("%d lines", len(lines))
	}
	for _, bad := range []string{`{`, `{"role":"system","parts":[{"type":"text","text":"x"}]}`, `null`} {
		if lines := parseMessage("m", 1, []byte(bad)); lines != nil {
			t.Fatalf("%s gave %d lines", bad, len(lines))
		}
	}
}

func TestModelName(t *testing.T) {
	for _, c := range [][4]string{
		{"magpie:lithe/gpt", "magpie", "lithe/gpt", "magpie"},
		{"claude-code-acp:opus", "", "opus", "claude-code-acp"},
		{"plugin:x:openai:gpt", "plugin", "gpt", "openai"},
		{"mx3k9:gpt", "mx3k9", "gpt", ""},
		{"bad name", "magpie", "", "magpie"},
	} {
		if model, provider := modelName(c[0], c[1]); model != c[2] || provider != c[3] {
			t.Errorf("%v: %q %q", c, model, provider)
		}
	}
}

func said(kind string, weight weight, text string) entry {
	return entry{weight, encodeLine(record{Type: kind, Text: text, Time: 1, ID: "x"})}
}

// all gives the files of every source by the ID of their conversation.
func all(t *testing.T, chats map[string]*chat) map[string][]byte {
	t.Helper()
	found := map[string][]byte{}
	for _, source := range sources {
		files, err := snapshot(t.Context(), chats, source)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			for id := range chats {
				if filename(id) == file.name {
					if found[id] != nil {
						t.Fatal("two sources have the same conversation")
					}
					found[id] = file.data
				}
			}
		}
	}
	return found
}

func TestSubagentsAndBranches(t *testing.T) {
	lines := []entry{said("user", answer, "hi")}
	chats := map[string]*chat{
		"root":   {id: "root", created: 1, updated: 2}, // empty, but it has subagents
		"child":  {id: "child", lead: "root", lines: lines},
		"grand":  {id: "grand", lead: "child", lines: lines, cwd: "/w"},
		"branch": {id: "branch", origin: "root", lines: lines},
		"orphan": {id: "orphan", lead: "hidden", lines: lines},
		"empty":  {id: "empty"},
		"a":      {id: "a", lead: "b", lines: lines},
		"b":      {id: "b", lead: "a", lines: lines},
	}
	files := all(t, chats)
	if len(files) != 7 || files["empty"] != nil {
		t.Fatalf("%d files", len(files))
	}
	for id, want := range map[string][4]string{
		"root": {"root", "", "", ""}, "child": {"root", "child", "", ""}, "grand": {"root", "grand", "child", ""},
		"branch": {"branch", "", "", "root"}, "orphan": {"orphan", "", "", ""}, "a": {"a", "", "", ""}, "b": {"b", "", "", ""},
	} {
		h, _ := decodeLines(t, files[id])
		if got := [4]string{h.Session, h.Thread, h.Parent, h.Origin}; got != want {
			t.Errorf("%s: %v, want %v", id, got, want)
		}
	}
}

func TestUsageFollowsItsReplyOnTheActivePath(t *testing.T) {
	usage := func(id, message string, at int64) call {
		return call{message, record{Type: "call", ID: id, Time: at, Tokens: &tokens{}}}
	}
	c := &chat{id: "c", path: []string{"q", "a", "a", "gone"}, messages: map[string]message{
		"q": {10, []entry{said("user", answer, "q")}}, "a": {20, []entry{said("assistant", answer, "a")}}, "old": {15, []entry{said("assistant", answer, "old")}},
	}, calls: []call{usage("u-a", "a", 30), usage("u-old", "old", 15), usage("u-aux", "", 40)}}
	c.arrange()
	_, got := decodeLines(t, append([]byte("{}\n"), slices.Concat(linesOf(c)...)...))
	var order []string
	for _, r := range got {
		order = append(order, r.Text+r.ID)
	}
	if want := "qx u-old ax u-a u-aux"; strings.Join(order, " ") != want {
		t.Fatalf("%v, want %v", order, want)
	}
}

func linesOf(c *chat) (lines [][]byte) {
	for _, line := range c.lines {
		lines = append(lines, line.line)
	}
	return lines
}

func TestWhatDoesNotFitIsLeftOutByWeightAndAge(t *testing.T) {
	big := strings.Repeat("x", 60<<10)
	c := &chat{id: "c", created: 1, updated: 2}
	for i := range 100 {
		c.lines = append(c.lines, said("user", answer, fmt.Sprint("q", i)), said("assistant", narration, big), said("tool", tool, big),
			entry{required, encodeLine(record{Type: "call", ID: fmt.Sprint(i), Time: 1, Tokens: &tokens{}})})
	}
	_, got := decodeLines(t, all(t, map[string]*chat{"c": c})["c"])
	count := map[string]int{}
	for _, r := range got {
		count[r.Type]++
	}
	if count["call"] != 100 || count["user"] != 100 || count["assistant"] != 100 || count["tool"] < 30 || count["tool"] >= 100 {
		t.Fatalf("%v", count)
	}
	if got[0].Type != "note" || got[0].Messages != 0 || got[0].Tools != 100-count["tool"] || got[len(got)-2].Type != "tool" {
		t.Fatalf("%+v", got[0])
	}
}

func TestUsageIsNeverCountedInPart(t *testing.T) {
	line := entry{required, encodeLine(record{Type: "call", ID: strings.Repeat("k", 1000)})}
	c := &chat{id: "c", lines: slices.Repeat([]entry{line}, maxFileBytes/1000)}
	if _, err := snapshot(t.Context(), map[string]*chat{"c": c}, sourceOf("c")); err != errLimit {
		t.Fatal(err)
	}
}
