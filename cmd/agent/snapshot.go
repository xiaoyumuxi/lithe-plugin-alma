package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
)

// Lithe takes 16 MiB of converted sessions from one source, whatever number of pages they come in,
// and 8 MiB in one file. The conversations are therefore spread over the sources of the manifest.
var sources = []string{"chats-1", "chats-2", "chats-3", "chats-4"}

const (
	maxFiles     = 4096
	maxFileBytes = 8 << 20
	// A page ends where the next line does not fit, so some pages stay partly empty.
	maxSnapshotBytes = 16 << 20
	// noteBytes is room for the line that tells what was left out.
	noteBytes = 128
)

// header is the first line of a file.
type header struct {
	Version int    `json:"alma"`
	Session string `json:"session"`
	Title   string `json:"title,omitempty"`
	CWD     string `json:"cwd,omitempty"`
	First   int64  `json:"first,omitempty"`
	Last    int64  `json:"last,omitempty"`
	// Origin is the conversation this one was branched from.
	Origin string `json:"origin,omitempty"`
	// Thread is this conversation when it is a subagent of Session, and Parent the subagent that
	// started it, if it was not Session itself.
	Thread string `json:"thread,omitempty"`
	Parent string `json:"parent,omitempty"`
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func filename(id string) string { return "alma-" + digest([]byte(id)) + ".jsonl" }

func sourceOf(id string) string {
	return sources[int(sha256.Sum256([]byte(id))[0])%len(sources)]
}

type snapshotFile struct {
	name string
	data []byte
}

// root is the conversation a subagent belongs to in the end, or c itself.
func root(chats map[string]*chat, c *chat) *chat {
	top := c
	for range len(chats) {
		lead := chats[top.lead]
		if lead == nil {
			return top
		}
		top = lead
	}
	return c // they started each other
}

// snapshot is the files of a source, by name.
func snapshot(ctx context.Context, chats map[string]*chat, source string) ([]snapshotFile, error) {
	leads := map[*chat]bool{}
	for _, c := range chats {
		if len(c.lines) > 0 {
			if top := root(chats, c); top != c {
				leads[top] = true
			}
		}
	}
	var chosen []*chat
	for _, c := range chats {
		if sourceOf(c.id) == source && (len(c.lines) > 0 || leads[c]) {
			chosen = append(chosen, c)
		}
	}
	// What was active last gets room first.
	slices.SortFunc(chosen, func(a, b *chat) int { return cmp.Or(cmp.Compare(b.updated, a.updated), cmp.Compare(a.id, b.id)) })
	chosen = chosen[:min(len(chosen), maxFiles)]

	first, sizes, keep, total := make([][]byte, len(chosen)), make([]int, len(chosen)), make([][]bool, len(chosen)), 0
	for i, c := range chosen {
		h := header{Version: 1, Session: c.id, Title: c.title, CWD: c.cwd, First: c.created, Last: max(c.created, c.updated)}
		if top := root(chats, c); top != c {
			h.Session, h.Thread = top.id, c.id
			if c.lead != top.id {
				h.Parent = c.lead
			}
		} else if identifier.MatchString(c.origin) && c.origin != c.id {
			h.Origin = c.origin
		}
		first[i], keep[i] = encodeLine(h), make([]bool, len(c.lines))
		sizes[i] = len(first[i]) + noteBytes
		total += sizes[i]
	}
	for level := range weights {
		for i, c := range chosen {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			for at := len(c.lines) - 1; at >= 0; at-- {
				line := c.lines[at]
				if line.weight != level {
					continue
				}
				if sizes[i]+len(line.line) > maxFileBytes || total+len(line.line) > maxSnapshotBytes {
					if level == required {
						return nil, errLimit // never count usage in part
					}
					break
				}
				keep[i][at] = true
				sizes[i] += len(line.line)
				total += len(line.line)
			}
		}
	}

	files := make([]snapshotFile, len(chosen))
	for i, c := range chosen {
		note := record{Type: "note"}
		for at, line := range c.lines {
			if keep[i][at] {
				continue
			}
			if line.weight == tool {
				note.Tools++
			} else {
				note.Messages++
			}
		}
		data := append(make([]byte, 0, sizes[i]), first[i]...)
		if note.Tools+note.Messages > 0 {
			data = append(data, encodeLine(note)...)
		}
		for at, line := range c.lines {
			if keep[i][at] {
				data = append(data, line.line...)
			}
		}
		files[i] = snapshotFile{filename(c.id), data}
	}
	slices.SortFunc(files, func(a, b snapshotFile) int { return cmp.Compare(a.name, b.name) })
	return files, nil
}
