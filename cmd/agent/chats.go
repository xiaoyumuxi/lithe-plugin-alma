package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// chat is a conversation of Alma as it goes into a snapshot.
type chat struct {
	id, title, cwd string
	created        int64
	updated        int64
	// lead is the conversation that started this one as its subagent, and origin the one it was
	// branched from.
	lead, origin string
	path         []string
	messages     map[string]message
	calls        []call
	// lines are the messages and calls in order, once they are arranged.
	lines []entry
}

type message struct {
	at    int64
	lines []entry
}

type call struct {
	message string
	record  record
}

// weight is how soon a line is left out when a snapshot has no room for everything.
type weight uint8

const (
	required  weight = iota // usage
	answer                  // what the user wrote, and the last text of a reply
	narration               // what a reply says between its tool calls
	tool                    // one line per tool call
	weights
)

type entry struct {
	weight weight
	line   []byte
}

// record is one line of a snapshot after the first.
type record struct {
	// Type is user, assistant, tool, call or note.
	Type string `json:"t"`
	ID   string `json:"id,omitempty"`
	Time int64  `json:"at,omitempty"`
	Text string `json:"text,omitempty"`

	// Of a tool call.
	Name   string `json:"name,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Failed bool   `json:"failed,omitempty"`

	// Of a model call.
	Model    string  `json:"model,omitempty"`
	Provider string  `json:"provider,omitempty"`
	Purpose  string  `json:"purpose,omitempty"`
	Tokens   *tokens `json:"tokens,omitempty"`

	// Of a note: how many messages and tool calls the snapshot has no room for.
	Messages int `json:"messages,omitempty"`
	Tools    int `json:"tools,omitempty"`
}

type tokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Read      int64 `json:"cacheRead"`
	Write     int64 `json:"cacheWrite5m"`
	Reasoning int64 `json:"reasoning"`
}

const (
	maxText  = 64 << 10
	maxLabel = 160
	maxTitle = 512
)

var (
	identifier = regexp.MustCompile(`^[!-~]{1,200}$`)
	modelLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+/-]{0,119}$`)
	// A provider the user added has a random ID, which has digits and would tell nobody anything.
	providerLabel = regexp.MustCompile(`^[a-z][a-z-]{1,40}$`)
)

func encodeLine(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err) // only strings and numbers
	}
	return append(data, '\n')
}

func clip(text string, size int) string {
	if len(text) <= size {
		return text
	}
	for size > 0 && !utf8.RuneStart(text[size]) {
		size--
	}
	return text[:size] + "…"
}

func oneLine(text string, size int) string {
	return clip(strings.Join(strings.FieldsFunc(text, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " "), size)
}

func milliseconds(text string) int64 {
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return 0
	}
	return max(at.UnixMilli(), 0)
}

// modelName is the name without the prefixes Alma puts before it, "" for a malformed one.
func modelName(name, provider string) (model, from string) {
	name = strings.TrimSpace(name)
	if strings.HasPrefix(name, "plugin:") {
		parts := strings.SplitN(name, ":", 4)
		if len(parts) != 4 {
			return "", ""
		}
		provider, name = parts[2], parts[3]
	} else if rest, ok := strings.CutPrefix(name, provider+":"); ok && provider != "" {
		name = rest
	} else if before, rest, ok := strings.Cut(name, ":"); ok {
		provider, name = before, rest
	}
	if !modelLabel.MatchString(name) {
		name = ""
	}
	if !providerLabel.MatchString(provider) {
		provider = ""
	}
	return name, provider
}

const eligible = ` t.id <> '' AND t.is_incognito = 0
 AND instr(trim(COALESCE(t.title, '')), '⏰ Cron:') <> 1
 AND CASE WHEN t.metadata IS NULL OR t.metadata = '' THEN 1
          WHEN json_valid(t.metadata) THEN json_type(t.metadata)='object' AND COALESCE(json_extract(t.metadata,'$.isCron'), 0) = 0
          ELSE 0 END`

const chatQuery = `SELECT t.id, t.title, t.created_at, t.updated_at,
 CASE WHEN w.remote_host_id IS NULL THEN w.path END,
 json_extract(NULLIF(t.metadata,''),'$.leadParentId'), json_extract(NULLIF(t.metadata,''),'$.branchOf'),
 json_extract(NULLIF(t.metadata,''),'$.activePath')
 FROM chat_threads t LEFT JOIN workspaces w ON w.id = t.workspace_id WHERE` + eligible

// What a subagent inside a reply said has the tool call it ran under.
const messageQuery = `SELECT thread_id, id, timestamp, updated_at FROM chat_messages WHERE parent_tool_call_id IS NULL ORDER BY timestamp, id`

func usageQuery(table, message, purpose string) string {
	return `SELECT u.id, u.thread_id, u.timestamp, u.model, u.provider_id, u.input_tokens, u.output_tokens,
 u.cached_input_tokens, u.cache_write_input_tokens, u.reasoning_tokens, ` + message + `, ` + purpose + `
 FROM ` + table + ` u JOIN chat_threads t ON t.id = u.thread_id WHERE` + eligible + ` ORDER BY u.timestamp, u.id`
}

// parsed is what a message said when it was last changed at updated.
type parsed struct {
	updated string
	lines   []entry
}

// readChats reads every conversation Lithe may show, and how many usage records make no sense. Of
// the messages it only reads those that changed since before.
func readChats(ctx context.Context, path string, before map[string]parsed) (map[string]*chat, map[string]parsed, uint64, error) {
	chats, now, skipped := map[string]*chat{}, map[string]parsed{}, uint64(0)
	err := readDatabase(ctx, path, func(db *database, hasAux bool) error {
		if err := db.each(chatQuery, func(r row) {
			c := &chat{id: r.text(0), title: oneLine(r.text(1), maxTitle), created: milliseconds(r.text(2)), updated: milliseconds(r.text(3)),
				lead: r.text(5), origin: r.text(6), messages: map[string]message{}}
			if cwd := r.text(4); filepath.IsAbs(cwd) && len(cwd) <= 4096 && !strings.ContainsFunc(cwd, unicode.IsControl) {
				c.cwd = cwd
			}
			// Without a valid path the messages are shown by their time.
			_ = json.Unmarshal(r.bytes(7), &c.path)
			if identifier.MatchString(c.id) {
				chats[c.id] = c
			}
		}); err != nil {
			return err
		}
		if err := readMessages(db, chats, before, now); err != nil {
			return err
		}
		tables := []struct{ name, message, purpose string }{{"usage_records", "u.message_id", "'main'"}}
		if hasAux {
			tables = append(tables, struct{ name, message, purpose string }{"aux_usage_records", "''", "u.purpose"})
		}
		for _, table := range tables {
			seen := map[string]bool{}
			if err := db.each(usageQuery(table.name, table.message, table.purpose), func(r row) {
				c, key := chats[r.text(1)], digest([]byte(table.name + "\x00" + r.text(0)))[:32]
				if c == nil || seen[key] {
					return
				}
				seen[key] = true
				if used, ok := usageOf(r); ok {
					used.ID = key
					c.calls = append(c.calls, call{r.text(10), used})
				} else {
					skipped++
				}
			}); err != nil {
				return err
			}
		}
		return nil
	})
	return chats, now, skipped, err
}

func usageOf(r row) (record, bool) {
	var counts [5]int64
	for i := range counts {
		count, ok := r.count(5 + i)
		if !ok {
			return record{}, false
		}
		counts[i] = count
	}
	input, output, read, write, reasoning := counts[0], counts[1], counts[2], counts[3], counts[4]
	used := record{Type: "call", Time: milliseconds(r.text(2)),
		// Alma counts the cache in the input and reasoning in the output. Some providers report a
		// few reasoning tokens more than output tokens.
		Tokens: &tokens{Input: max(input-read-write, 0), Output: output, Read: read, Write: write, Reasoning: min(reasoning, output)}}
	used.Model, used.Provider = modelName(r.text(3), r.text(4))
	if purpose := r.text(11); providerLabel.MatchString(purpose) {
		used.Purpose = purpose
	}
	return used, used.Time > 0
}

func readMessages(db *database, chats map[string]*chat, before, now map[string]parsed) error {
	type stamp struct{ chat, id, updated string }
	var changed []stamp
	place := func(c *chat, id string, at int64, lines []entry) { c.messages[id] = message{at, lines} }
	if err := db.each(messageQuery, func(r row) {
		c := chats[r.text(0)]
		if c == nil {
			return
		}
		id, updated := r.text(1), r.text(3)
		known, ok := before[id]
		if ok = ok && known.updated == updated; ok {
			now[id] = known
		} else {
			changed = append(changed, stamp{c.id, id, updated})
		}
		place(c, id, milliseconds(r.text(2)), known.lines)
	}); err != nil {
		return err
	}
	// Conversations branch when the user edits a message or asks for another reply. Alma shows the
	// path that is active, and so does the snapshot.
	for _, c := range chats {
		if len(c.path) == 0 {
			for id := range c.messages {
				c.path = append(c.path, id)
			}
			slices.SortFunc(c.path, func(a, b string) int {
				return cmp.Or(cmp.Compare(c.messages[a].at, c.messages[b].at), cmp.Compare(a, b))
			})
		}
	}
	active := map[string]bool{}
	for _, c := range chats {
		for _, id := range c.path {
			active[id] = true
		}
	}
	find, err := db.lookup(`SELECT message FROM chat_messages WHERE id = ?1`)
	if err != nil {
		return err
	}
	defer find.close()
	for _, item := range changed {
		if !active[item.id] {
			continue
		}
		c := chats[item.chat]
		at := c.messages[item.id].at
		var lines []entry
		if err := find.each(item.id, func(r row) { lines = parseMessage(item.id, at, r.bytes(0)) }); err != nil {
			return err
		}
		now[item.id] = parsed{item.updated, lines}
		place(c, item.id, at, lines)
	}
	return nil
}

type messagePart struct {
	Type, Text, State, ToolName, ToolCallID, Filename, MediaType string
	Input                                                        json.RawMessage
}

// parseMessage keeps what was said and one line per tool call. Reasoning and what tools answered are
// most of Alma's database and stay there.
func parseMessage(id string, at int64, data []byte) []entry {
	var said struct {
		Role  string
		Parts []messagePart
	}
	var mistyped *json.UnmarshalTypeError
	if err := json.Unmarshal(data, &said); err != nil && !errors.As(err, &mistyped) || said.Role != "user" && said.Role != "assistant" {
		return nil
	}
	var lines []entry
	last := -1
	for index, part := range said.Parts {
		// Message IDs become part of what Lithe calls a message.
		name := digest([]byte(id))[:16] + "-" + strconv.Itoa(index)
		switch {
		case part.Type == "text" || part.Type == "file":
			text := part.Text
			if part.Type == "file" {
				text = "[" + oneLine(cmp.Or(part.Filename, part.MediaType, "file"), maxLabel) + "]"
			} else if said.Role == "user" {
				text = withoutReminders(text)
			}
			if text = clip(strings.TrimSpace(text), maxText); text == "" {
				continue
			}
			importance := answer
			if said.Role == "assistant" {
				importance = narration
				if part.Type == "text" {
					last = len(lines)
				}
			}
			lines = append(lines, entry{importance, encodeLine(record{Type: said.Role, ID: name, Time: at, Text: text})})
		case strings.HasPrefix(part.Type, "tool-") || part.Type == "dynamic-tool":
			called := describeTool(part)
			called.Type, called.ID, called.Time = "tool", name, at
			lines = append(lines, entry{tool, encodeLine(called)})
		}
	}
	if last >= 0 {
		lines[last].weight = answer
	}
	return lines
}

// withoutReminders drops the context Alma puts before what the user wrote.
func withoutReminders(text string) string {
	for {
		rest, ok := strings.CutPrefix(strings.TrimSpace(text), "<system-reminder>")
		if !ok {
			return text
		}
		if _, rest, ok = strings.Cut(rest, "</system-reminder>"); !ok {
			return text
		}
		text = rest
	}
}

var toolKinds = map[string]string{
	"Bash": "execute", "Terminal": "execute", "run_script": "execute", "BashOutput": "execute", "KillShell": "execute",
	"Read": "read", "Read File": "read", "Edit": "edit", "Write": "edit", "Grep": "search", "Glob": "search",
	"ToolSearch": "search", "WebSearch": "search", "WebFetch": "fetch",
}

func describeTool(part messagePart) record {
	name := cmp.Or(part.ToolName, strings.TrimPrefix(part.Type, "tool-"))
	kind := toolKinds[name]
	var input struct {
		Description, Command, CommandLine, Path, Pattern, Query, URL, Skill any
		FilePath                                                            any `json:"file_path"`
	}
	_ = json.Unmarshal(part.Input, &input)
	title := ""
	for _, value := range []any{input.Description, input.Command, input.CommandLine, input.FilePath, input.Path, input.Pattern, input.Query, input.URL, input.Skill} {
		if text, ok := value.(string); ok && title == "" {
			title = oneLine(text, maxLabel)
		}
	}
	// An agent that Alma runs may name a tool call by its whole command.
	if kind == "" && strings.ContainsAny(name, " \n") || len(name) > 64 {
		title, name = cmp.Or(oneLine(name, maxLabel), title), ""
	}
	return record{Name: oneLine(name, 64), Kind: cmp.Or(kind, "other"), Text: title, Failed: part.State == "output-error"}
}

// arrange puts the usage of a conversation after the replies it is of.
func (c *chat) arrange() {
	shown := map[string]bool{}
	for _, id := range c.path {
		shown[id] = true
	}
	of, rest := map[string][]record{}, []record{}
	for _, used := range c.calls {
		if _, known := c.messages[used.message]; known && shown[used.message] {
			of[used.message] = append(of[used.message], used.record)
		} else {
			rest = append(rest, used.record)
		}
	}
	slices.SortStableFunc(rest, func(a, b record) int { return cmp.Or(cmp.Compare(a.Time, b.Time), cmp.Compare(a.ID, b.ID)) })
	add := func(used record) { c.lines = append(c.lines, entry{required, encodeLine(used)}) }
	c.lines = nil
	for _, id := range c.path {
		said, ok := c.messages[id]
		if !ok || !shown[id] {
			continue
		}
		shown[id] = false // once, even if the path were to repeat it
		for len(rest) > 0 && rest[0].Time < said.at {
			add(rest[0])
			rest = rest[1:]
		}
		c.lines = append(c.lines, said.lines...)
		for _, used := range of[id] {
			add(used)
		}
	}
	for _, used := range rest {
		add(used)
	}
}
