package claudecode

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// History 는 사람이 대화 화면에서 친 말의 이력(설정 폴더의 history.jsonl)이 다루는 세션과 기간이다.
// Claude Code 는 사람이 말을 칠 때마다 여기에 세션 id 와 시각을 한 줄 남기고, 비대화형 실행(-p, SDK)은 남기지 않는다.
type History struct {
	sessions    map[string]bool
	first, last time.Time
}

// HistoryPath 는 세션 기록(<설정 폴더>/projects/<프로젝트>/<id>.jsonl)과 같은 설정 폴더의 이력 파일이다.
func HistoryPath(transcript string) string {
	return filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(transcript))), "history.jsonl")
}

// ReadHistory 는 이력을 읽는다. 세션 id 와 시각이 모두 있는 줄만 센다. 파일이 없거나 형식이 다르면 아무 때도 덮지 않는 이력이다.
func ReadHistory(path string) *History {
	h := &History{sessions: map[string]bool{}}
	f, err := os.Open(path)
	if err != nil {
		return h
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := r.ReadBytes('\n')
		var l struct {
			SessionID string `json:"sessionId"`
			Timestamp int64  `json:"timestamp"`
		}
		if json.Unmarshal(line, &l) == nil && l.SessionID != "" && l.Timestamp > 0 {
			t := time.UnixMilli(l.Timestamp)
			h.sessions[l.SessionID] = true
			if h.first.IsZero() || t.Before(h.first) {
				h.first = t
			}
			if t.After(h.last) {
				h.last = t
			}
		}
		if err != nil {
			return h
		}
	}
}

// Lacks 는 이력이 그때를 덮는데도 그 세션이 없는가다. 이력이 그 앞에서 끝났거나 뒤에 시작했으면 모르는 것이라 false 다.
func (h *History) Lacks(session string, at time.Time) bool {
	return !h.sessions[session] && !h.first.IsZero() && !at.Before(h.first) && !at.After(h.last)
}
