package claudecode

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadRecord(t *testing.T) {
	long := strings.Repeat("가", toolInputRunes+500)
	lines := []string{
		`{"type":"user","uuid":"1","timestamp":"2026-12-01T10:00:00.000Z","cwd":"/w","message":{"content":"해 줘"}}`,
		`{"type":"assistant","uuid":"2","timestamp":"2026-12-01T10:00:01.000Z","message":{"content":[{"type":"thinking","thinking":"속생각"}]}}`,
		`{"type":"assistant","uuid":"3","timestamp":"2026-12-01T10:00:02.000Z","message":{"content":[{"type":"tool_use","id":"t1","name":"Write","input":{"content":"` + long + `"}}]}}`,
		`{"type":"user","uuid":"4","timestamp":"2026-12-01T10:00:03.000Z","message":{"content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"막혔다"}]}}`,
		`{"type":"assistant","uuid":"5","timestamp":"2026-12-01T10:00:04.000Z","message":{"content":[{"type":"tool_use","id":"t2","name":"Bash","input":{"command":"heka find 규칙"}}]}}`,
		`{"type":"user","uuid":"6","timestamp":"2026-12-01T10:00:05.000Z","message":{"content":[{"type":"tool_result","tool_use_id":"t2","content":"[rule-a] 글\n    [rule-b] 본문 속의 글\n\n[rule-c] 글"}]}}`,
		`{"type":"assistant","uuid":"7","isSidechain":true,"timestamp":"2026-12-01T10:00:06.000Z","message":{"content":[{"type":"text","text":"서브"}]}}`,
		`{"type":"user","uuid":"8","isMeta":true,"timestamp":"2026-12-01T10:00:06.000Z","message":{"content":"안내"}}`,
		`{"type":"assistant","uuid":"9","timestamp":"2026-12-01T10:00:07.000Z","message":{"content":[{"type":"text","text":"끝"}]}}`,
		`{"type":"assistant","uuid":"9","timestamp":"2026-12-01T10:00:07.000Z","message":{"content":[{"type":"text","text":"끝"}]}}`,
		`{깨진 줄`,
	}
	p := filepath.Join(t.TempDir(), "s1.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	rec, err := ReadRecord(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range rec.Entries {
		got = append(got, e.UUID+":"+e.Kind)
	}
	if strings.Join(got, " ") != "1:user 3:tool 5:tool 9:assistant" || rec.Cwd != "/w" {
		t.Errorf("토막 = %v, cwd %q", got, rec.Cwd)
	}
	if w := rec.Entries[1].Text; !strings.HasSuffix(w, "자 줄임)\n(실패) 막혔다") || len([]rune(w)) > toolInputRunes+100 {
		t.Errorf("도구 호출 = %d자, 끝 %q", len([]rune(w)), string([]rune(w)[len([]rune(w))-30:]))
	}
	if len(rec.Found) != 2 || rec.Found[0].ID != "rule-a" || rec.Found[1].ID != "rule-c" {
		t.Errorf("조회로 받은 항목 = %+v", rec.Found)
	}
	if !IsMainTranscript("/x/abc.jsonl", "abc") || IsMainTranscript("/x/abc/transcript.jsonl", "abc") {
		t.Error("본체 기록을 가리지 못함")
	}
}

// 도구 호출을 거절하며 친 글은 줄이지 않고 사용자의 글로 넣는다.
func TestReadRecordRejection(t *testing.T) {
	said := strings.Repeat("고쳐 줘 ", 200) + "끝"
	head := "The user doesn't want to proceed with this tool use. The tool use was rejected (eg. if it was a file edit, the new_string was NOT written to the file). To tell you how to proceed, the user said:\n"
	note := "\n\nNote: The user's next message may contain a correction or preference. Pay close attention."
	for name, extra := range map[string]map[string]any{"칸이 있음": {"userFeedback": said}, "칸이 없음": {}} {
		row := map[string]any{"type": "user", "uuid": "3", "timestamp": "2026-12-01T10:00:02.000Z", "message": map[string]any{"content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "t1", "is_error": true, "content": head + said + note}}}}
		for k, v := range extra {
			row[k] = v
		}
		b, _ := json.Marshal(row)
		p := filepath.Join(t.TempDir(), "s1.jsonl")
		if err := os.WriteFile(p, []byte(`{"type":"assistant","uuid":"2","timestamp":"2026-12-01T10:00:01.000Z","message":{"id":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"x"}}]}}`+"\n"+string(b)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		rec, err := ReadRecord(p, nil)
		if err != nil || len(rec.Entries) != 2 || rec.Entries[1].Kind != EntryUser || rec.Entries[1].Text != said || rec.Messages != 2 {
			t.Errorf("%s: %v %d토막", name, err, len(rec.Entries))
			continue
		}
		if strings.Contains(rec.Entries[0].Text, "고쳐 줘") || !strings.Contains(rec.Entries[0].Text, "거절함") {
			t.Errorf("%s: 도구 호출 = %q", name, rec.Entries[0].Text)
		}
	}
}

// 한 메시지의 두 도구 호출 사이에 사용자의 말이 적혀도, 모델은 그 메시지를 다 쓴 뒤에야 보았다. 토막은 보인 순서로 놓는다.
func TestReadRecordOrdersBySeen(t *testing.T) {
	p := filepath.Join(t.TempDir(), "s.jsonl")
	call := func(uuid, ts, id string) string {
		return `{"type":"assistant","uuid":"` + uuid + `","timestamp":"` + ts + `","message":{"id":"msg","content":[{"type":"tool_use","id":"` + id + `","name":"Bash","input":{}}]}}`
	}
	body := strings.Join([]string{call("a1", "2026-12-01T10:00:00Z", "t1"),
		`{"type":"user","uuid":"u2","timestamp":"2026-12-01T10:00:05Z","message":{"content":"잠깐"}}`,
		call("a3", "2026-12-01T10:00:06Z", "t2")}, "\n")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, err := ReadRecord(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, e := range rec.Entries {
		got += e.UUID + " "
	}
	if got != "a1 a3 u2 " {
		t.Errorf("순서 = %s", got)
	}
}
