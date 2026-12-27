package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/Lithe-IDEA/Lithe-core-rust/shared/plugins/sdk/go/lithe"
	"github.com/xiaoyumuxi/lithe-plugin-alma/internal/usage"
)

type line struct {
	Offset int64  `json:"offset"`
	Length int64  `json:"length"`
	Text   string `json:"text"`
}

type request struct {
	Agent  string `json:"agentID"`
	Source string `json:"sourceID"`
	Path   string `json:"path"`
	Lines  []line `json:"lines"`
	Mode   string `json:"mode"`
	Items  []struct {
		Path  string   `json:"path"`
		Lines []string `json:"lines"`
	} `json:"items"`
}

type span struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

type charge struct {
	usage.Record
	Range      span `json:"range"`
	Compaction bool `json:"compaction"`
}

type object = map[string]any

func invalid(call *lithe.Context) error {
	msg := "Invalid Alma usage snapshot. Refresh session records."
	if lang, _ := call.Backend().Locale(); strings.HasPrefix(strings.ToLower(lang), "zh") {
		msg = "Alma 用量快照无效，请重新同步记录。"
	}
	return lithe.NewPluginError("alma.invalidExport", msg)
}

func header(text, path string) (usage.Header, bool) {
	var h usage.Header
	ok := json.Unmarshal([]byte(text), &h) == nil && usage.ID.MatchString(h.Digest) &&
		usage.ID.MatchString(h.Session) && filepath.Base(path) == usage.Filename(h.Session) && h.First > 0 && h.Last >= h.First
	return h, ok
}

// Never open a path. Only Core can supply authorized ranges. Each call is
// self-contained so later chunks do not overwrite the session's first time.
func scan(req request, call *lithe.Context) (any, error) {
	sessions := []object{}
	calls := []charge{}
	seen := map[string]usage.Record{}
	if len(req.Lines) == 0 {
		return nil, invalid(call)
	}
	for _, l := range req.Lines {
		if err := call.CheckCancelled(); err != nil {
			return nil, err
		}
		r := span{l.Offset, l.Offset + l.Length}
		if l.Offset < 0 || r.End <= l.Offset || len(l.Text) > 1024 || l.Length < int64(len(l.Text)) || l.Length > int64(len(l.Text))+2 {
			return nil, invalid(call)
		}
		if l.Offset == 0 {
			h, ok := header(l.Text, req.Path)
			if !ok {
				return nil, invalid(call)
			}
			sessions = append(sessions, object{"sessionID": h.Session, "startedAtMs": h.First, "updatedAtMs": h.Last, "titleRange": r})
			continue
		}
		var rec usage.Record
		if json.Unmarshal([]byte(l.Text), &rec) != nil || !rec.Valid() || filepath.Base(req.Path) != usage.Filename(rec.Session) {
			return nil, invalid(call)
		}
		if old, ok := seen[rec.Key]; ok {
			if old != rec {
				return nil, invalid(call)
			}
			continue
		}
		seen[rec.Key] = rec
		calls = append(calls, charge{Record: rec, Range: r})
	}
	return object{"sessions": sessions, "calls": calls, "spans": []object{}}, nil
}

func invoke(params json.RawMessage, call *lithe.Context) (any, error) {
	call.SuppressSuccessDiagnostics()
	if call.FunctionID() == "alma.sessions.convert" {
		return convert(params, call)
	}
	var req request
	if json.Unmarshal(params, &req) != nil || req.Agent != "alma" || req.Source != "usage" {
		return nil, invalid(call)
	}
	if call.FunctionID() == "alma.sessions.scan" {
		return scan(req, call)
	}
	if req.Items == nil || (req.Mode != "titles" && req.Mode != "messages") {
		return nil, invalid(call)
	}
	items := make([]object, len(req.Items))
	for i, item := range req.Items {
		if err := call.CheckCancelled(); err != nil {
			return nil, err
		}
		if req.Mode == "messages" {
			items[i] = object{"messages": []object{}}
			continue
		}
		if len(item.Lines) != 1 {
			return nil, invalid(call)
		}
		h, ok := header(item.Lines[0], item.Path)
		if !ok {
			return nil, invalid(call)
		}
		items[i] = object{"title": "Alma · " + h.Session[:12]}
	}
	return object{"items": items}, nil
}

func main() {
	backend := lithe.NewBackend("alma-agent").Version("0.0.2")
	for _, name := range []string{"alma.sessions.convert", "alma.sessions.scan", "alma.sessions.read"} {
		if backend.Function(name, invoke) != nil {
			os.Exit(1)
		}
	}
	os.Exit(backend.Listen())
}
