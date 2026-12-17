package usage

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// The only fields allowed to cross from the ledger into a converted usage record.
type Tokens struct {
	Input     int64 `json:"input"`
	Output    int64 `json:"output"`
	Read      int64 `json:"cacheRead"`
	Write     int64 `json:"cacheWrite5m"`
	Reasoning int64 `json:"reasoning"`
}

type Record struct {
	Session string `json:"sessionID"`
	Key     string `json:"key"`
	Time    int64  `json:"startedAtMs"`
	Model   string `json:"model,omitempty"`
	Tokens  Tokens `json:"tokens"`
}

// Core fingerprints only the edges of a file. A digest at byte zero makes
// even an in-place correction in the middle invalidate the old cursor.
type Header struct {
	Digest  string `json:"almaUsageV1"`
	Session string `json:"sessionID"`
	First   int64  `json:"startedAtMs"`
	Last    int64  `json:"updatedAtMs"`
}

var Model = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+/-]{0,119}$`)
var ID = regexp.MustCompile(`^[a-f0-9]{64}$`)

func Hash(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func Filename(id string) string { return "alma-" + id + ".jsonl" }

func (r Record) Valid() bool {
	t := r.Tokens
	for _, value := range []int64{t.Input, t.Read, t.Write, t.Output, t.Reasoning} {
		if value < 0 || value > 1<<50 {
			return false
		}
	}
	return ID.MatchString(r.Session) && ID.MatchString(r.Key) && r.Time > 0 &&
		(r.Model == "" || Model.MatchString(r.Model)) && t.Reasoning <= t.Output
}
