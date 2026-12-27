// The backend of the Alma plugin: it shows Lithe the conversations and the usage in Alma's database,
// which it only reads.
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Lithe-IDEA/Lithe-core-rust/shared/plugins/sdk/go/lithe"
)

// version is set by build.py from plugin.json.
var version = "0.0.0"

const (
	convertFunction = "alma.sessions.convert"
	scanFunction    = "alma.sessions.scan"
	readFunction    = "alma.sessions.read"
	resolveFunction = "agentAdapter.resolveTool"
)

type line struct {
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	Text   string `json:"text"`
}

type request struct {
	Agent  string `json:"agentID"`
	Source string `json:"sourceID"`

	// Of scan.
	Path         string `json:"path"`
	Lines        []line `json:"lines"`
	State        *state `json:"state"`
	Threads      bool   `json:"threads"`
	PromptRanges bool   `json:"promptRanges"`

	// Of read.
	Mode  string `json:"mode"`
	Items []struct {
		Path  string   `json:"path"`
		Lines []string `json:"lines"`
	} `json:"items"`
	MessageIDs bool `json:"messageIDs"`
	ToolCalls  bool `json:"toolCalls"`
}

type span struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

// state is what a later chunk of a file needs of the ones before it.
type state struct {
	Session string `json:"session"`
	Thread  string `json:"thread,omitempty"`
	Prompt  *span  `json:"prompt,omitempty"`
}

type object = map[string]any

func chinese(call *lithe.Context) bool {
	language, _ := call.Backend().Locale()
	return strings.HasPrefix(strings.ToLower(language), "zh")
}

func invalid(call *lithe.Context) error {
	text := "Invalid Alma snapshot. Refresh session records."
	if chinese(call) {
		text = "Alma 快照无效，请重新同步记录。"
	}
	return lithe.NewPluginError("alma.invalidExport", text)
}

func headerOf(text, path string) (header, bool) {
	var h header
	if json.Unmarshal([]byte(text), &h) != nil || h.Version != 1 || !identifier.MatchString(h.Session) || h.Thread != "" && !identifier.MatchString(h.Thread) {
		return h, false
	}
	id := h.Session
	if h.Thread != "" {
		id = h.Thread
	}
	return h, filepath.Base(path) == filename(id)
}

// scan never opens a path: Lithe hands it the lines.
func scan(req request, call *lithe.Context) (any, error) {
	sessions, calls, spans, threads := []object{}, []object{}, []object{}, []object{}
	var at state
	if req.State != nil {
		at = *req.State
	}
	for _, l := range req.Lines {
		if err := call.CheckCancelled(); err != nil {
			return nil, err
		}
		here := span{l.Offset, l.Offset + l.Length}
		if l.Offset < 0 || l.Length <= 0 {
			return nil, invalid(call)
		}
		if l.Offset == 0 {
			h, ok := headerOf(l.Text, req.Path)
			if !ok {
				return nil, invalid(call)
			}
			at = state{Session: h.Session, Thread: h.Thread}
			about := object{"sessionID": h.Session, "titleRange": here}
			if h.First > 0 {
				about["startedAtMs"], about["updatedAtMs"] = h.First, h.Last
			}
			if h.Thread != "" {
				about["threadID"] = h.Thread
				if h.Parent != "" {
					about["parentThreadID"] = h.Parent
				}
				threads = append(threads, about)
				continue
			}
			if h.CWD != "" {
				about["cwd"] = h.CWD
			}
			if h.Origin != "" {
				about["parentSessionID"] = h.Origin
			}
			sessions = append(sessions, about)
			continue
		}
		var said record
		if at.Session == "" || json.Unmarshal([]byte(l.Text), &said) != nil {
			return nil, invalid(call)
		}
		switch said.Type {
		case "user", "assistant":
			found := object{"sessionID": at.Session, "range": here, "text": said.Text}
			if said.Time > 0 {
				found["atMs"] = said.Time
			}
			spans = append(spans, found)
			if said.Type == "user" {
				at.Prompt = &here
			}
		case "call":
			if said.Tokens == nil || said.ID == "" || said.Time <= 0 {
				return nil, invalid(call)
			}
			used := object{"key": said.ID, "sessionID": at.Session, "startedAtMs": said.Time, "tokens": said.Tokens, "compaction": false, "range": here}
			for name, value := range map[string]string{"threadID": at.Thread, "model": said.Model, "provider": said.Provider, "purpose": said.Purpose} {
				if value != "" {
					used[name] = value
				}
			}
			if req.PromptRanges && at.Prompt != nil {
				used["promptRange"] = at.Prompt
			}
			calls = append(calls, used)
		}
	}
	found := object{"sessions": sessions, "calls": calls, "spans": spans, "state": at}
	if req.Threads {
		found["threads"] = threads
	}
	return found, nil
}

func read(req request, call *lithe.Context) (any, error) {
	if req.Items == nil || req.Mode != "titles" && req.Mode != "messages" {
		return nil, invalid(call)
	}
	items := make([]object, len(req.Items))
	for i, item := range req.Items {
		if err := call.CheckCancelled(); err != nil {
			return nil, err
		}
		if req.Mode == "titles" {
			title := ""
			if len(item.Lines) > 0 {
				if h, ok := headerOf(item.Lines[0], item.Path); ok {
					title = h.Title
				}
			}
			items[i] = object{"title": title}
			continue
		}
		messages := []object{}
		for _, text := range item.Lines {
			var said record
			if json.Unmarshal([]byte(text), &said) != nil {
				continue
			}
			if message := messageOf(said, req, chinese(call)); message != nil {
				messages = append(messages, message)
			}
		}
		items[i] = object{"messages": messages}
	}
	return object{"items": items}, nil
}

func messageOf(said record, req request, chinese bool) object {
	message := object{"role": said.Type, "text": said.Text}
	switch said.Type {
	case "user", "assistant":
	case "tool":
		if said.Name != "" {
			message["toolName"] = said.Name
		}
		if req.ToolCalls {
			status := "completed"
			if said.Failed {
				status = "failed"
			}
			message["text"] = ""
			message["toolCallID"], message["status"], message["toolKind"] = said.ID, status, said.Kind
			if title := said.Text; title != "" {
				message["title"] = title
			} else if said.Name != "" {
				message["title"] = said.Name
			}
		}
	case "note":
		message["role"], message["text"] = "thought", noteText(said, chinese)
	default:
		return nil
	}
	if said.Time > 0 {
		message["atMs"] = said.Time
	}
	if req.MessageIDs && said.ID != "" {
		message["id"] = said.ID
	}
	return message
}

func invoke(params json.RawMessage, call *lithe.Context) (any, error) {
	call.SuppressSuccessDiagnostics()
	if call.FunctionID() == convertFunction {
		return convert(params, call)
	}
	var req request
	if json.Unmarshal(params, &req) != nil || req.Agent != "alma" || !slices.Contains(sources, req.Source) {
		return nil, invalid(call)
	}
	if call.FunctionID() == scanFunction {
		return scan(req, call)
	}
	return read(req, call)
}

func newBackend() (*lithe.Backend, error) {
	backend := lithe.NewBackend("alma-agent").Version(version)
	for _, name := range []string{convertFunction, scanFunction, readFunction} {
		if err := backend.Function(name, invoke); err != nil {
			return nil, err
		}
	}
	return backend, nil
}

func main() {
	backend, err := newBackend()
	if err != nil {
		os.Exit(1)
	}
	output := &protocol{}
	serveChannels(backend, output)
	os.Exit(backend.Serve(os.Stdin, &unframed{send: output.send}))
}
