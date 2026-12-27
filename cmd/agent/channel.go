package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"sync"

	"github.com/Lithe-IDEA/Lithe-core-rust/shared/plugins/sdk/go/lithe"
)

// Lithe Agent Manager talks to the plugin on channels of this extension point. On each the plugin
// serves its functions as it would to Lithe itself.
const (
	adapterPoint   = "lithe.agentAdapter"
	adapterVersion = 1
)

func serveChannels(backend *lithe.Backend, output *protocol) {
	host := backend.Handle()
	backend.OnChannel(func(channel *lithe.PluginChannel) error {
		if channel.Point() != adapterPoint || channel.Version() != adapterVersion {
			return nil
		}
		served, err := newBackend()
		if err != nil {
			return err
		}
		if err := served.Function(resolveFunction, func(params json.RawMessage, call *lithe.Context) (any, error) {
			call.SuppressSuccessDiagnostics()
			return resolveTool(host, params)
		}); err != nil {
			return err
		}
		// Which language Lithe has is said only to the plugin itself.
		locale, _ := host.Locale()
		served.Serve(&frames{channel: channel, locale: locale}, &unframed{send: func(text []byte) error {
			if isLog(text) {
				return output.send(text)
			}
			return channel.Send(string(text))
		}})
		return nil
	})
}

// resolveTool asks Lithe where the CLI is, which it only tells the plugin.
func resolveTool(host *lithe.BackendHandle, params json.RawMessage) (any, error) {
	var asked struct {
		Tool    string
		Context *lithe.WorkspaceContext
	}
	if err := json.Unmarshal(params, &asked); err != nil {
		return nil, err
	}
	found, err := host.Host().Tools().Resolve(asked.Tool, asked.Context)
	if err != nil {
		var refused *lithe.SdkError
		if !errors.As(err, &refused) {
			return nil, err
		}
		code := refused.Code()
		if refused.Details()["reason"] == "notFound" {
			code = "tool.notFound"
		}
		return nil, lithe.NewPluginError(code, refused.Message())
	}
	answer := object{"executable": found.Executable, "environment": found.Environment}
	if found.Home != "" {
		answer["home"] = found.Home
	}
	if found.Version != "" {
		answer["version"] = found.Version
	}
	return answer, nil
}

// frames are the messages of a channel with the headers a backend reads.
type frames struct {
	channel *lithe.PluginChannel
	locale  string
	rest    bytes.Buffer
}

func (f *frames) Read(buffer []byte) (int, error) {
	if f.rest.Len() == 0 {
		text, err := f.channel.Receive()
		if err != nil {
			return 0, io.EOF
		}
		text = initialized(text, f.locale)
		fmt.Fprintf(&f.rest, "Content-Length: %d\r\n\r\n%s", len(text), text)
	}
	return f.rest.Read(buffer)
}

// initialized adds to an initialize what the SDK needs and Lithe Agent Manager does not send: the
// language, and that failures can be logged. They go to Lithe's log, not onto the channel.
func initialized(text, locale string) string {
	if !bytes.Contains([]byte(text[:min(len(text), 512)]), []byte(`"initialize"`)) {
		return text
	}
	var message map[string]any
	if json.Unmarshal([]byte(text), &message) != nil || message["method"] != "initialize" {
		return text
	}
	params, _ := message["params"].(map[string]any)
	capabilities, _ := params["capabilities"].(map[string]any)
	experimental, _ := capabilities["experimental"].(map[string]any)
	if experimental == nil {
		return text
	}
	experimental["litheLogging"] = object{"versions": []int{lithe.LoggingVersion}}
	if _, ok := params["locale"]; !ok && locale != "" {
		params["locale"] = locale
	}
	changed, err := json.Marshal(message)
	if err != nil {
		return text
	}
	return string(changed)
}

// unframed takes the framed bytes a backend writes and hands on each whole message.
type unframed struct {
	send  func(text []byte) error
	bytes []byte
}

func (u *unframed) Write(buffer []byte) (int, error) {
	u.bytes = append(u.bytes, buffer...)
	for {
		head, rest, complete := bytes.Cut(u.bytes, []byte("\r\n\r\n"))
		if !complete {
			return len(buffer), nil
		}
		length, err := strconv.Atoi(string(bytes.TrimPrefix(head, []byte("Content-Length: "))))
		if err != nil {
			return 0, err
		}
		if len(rest) < length {
			return len(buffer), nil
		}
		if err := u.send(rest[:length]); err != nil {
			return 0, err
		}
		u.bytes = rest[length:]
	}
}

// protocol is standard output, which the backends of all channels log to.
type protocol struct{ mu sync.Mutex }

func (p *protocol) send(text []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := fmt.Fprintf(os.Stdout, "Content-Length: %d\r\n\r\n%s", len(text), text)
	return err
}

func isLog(text []byte) bool {
	var message struct{ Method string }
	return len(text) < 4096 && json.Unmarshal(text, &message) == nil && message.Method == "lithe/log"
}

func noteText(note record, chinese bool) string {
	if chinese {
		return fmt.Sprintf("这个对话较长，Lithe 没有收录较早的 %d 段文字和 %d 次工具调用。完整内容请在 Alma 里查看。", note.Messages, note.Tools)
	}
	return fmt.Sprintf("This conversation is long. Lithe has left out earlier texts (%d) and tool calls (%d). Alma has all of it.", note.Messages, note.Tools)
}
