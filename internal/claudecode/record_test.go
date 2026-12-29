package claudecode

import (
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
