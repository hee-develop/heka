package audit

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/ledger"
)

func ev(bucket, item string) EvidenceEvent {
	return EvidenceEvent{JudgedEvent: ledger.JudgedEvent{Bucket: bucket, Item: item}}
}

// 어김은 항목의 답과 확인된 사건이 함께 어김일 때만이고, 한쪽만이면 갈림이다.
func TestSettle(t *testing.T) {
	got := settle(map[string][]string{
		"a-both":     {"na", "violated", "kept"},
		"b-only-ans": {"violated"},
		"c-only-ev":  {"kept"},
		"d-kept":     {"na", "kept"},
		"e-na":       {"na"},
		"f-missing":  {"kept", "unanswered"},
	}, []EvidenceEvent{ev(ledger.BucketDelivered, "a-both"), ev(ledger.BucketDelivered, "c-only-ev"), ev(ledger.BucketDisputed, "b-only-ans")})
	want := "[{a-both violated} {b-only-ans split} {c-only-ev split} {d-kept kept} {e-na na} {f-missing unanswered}]"
	if fmt.Sprint(got) != want {
		t.Errorf("got  %v\nwant %s", got, want)
	}
}

func TestBucketTimes(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	reg := registry{exact: map[string]time.Time{"old": at.Add(-time.Hour), "new": at.Add(time.Hour)},
		by: map[string]time.Time{"committed": at.Add(-time.Hour), "late-commit": at.Add(time.Hour)}}
	del := map[string]time.Time{"old": at.Add(time.Minute)}
	for _, c := range []struct {
		item    string
		at, cut time.Time
		want    string
	}{
		{"old", at, at, ledger.BucketNotDelivered}, // 전달은 사건 뒤였다
		{"old", at.Add(time.Hour), at.Add(time.Hour), ledger.BucketDelivered},
		{"new", at, at, ledger.BucketUnregistered},
		{"committed", at, at, ledger.BucketNotDelivered},
		{"late-commit", at, at, ledger.BucketTimeUnknown}, // 커밋이 늦었을 뿐일 수 있다
		{"nowhere", at, at, ledger.BucketTimeUnknown},
		{"old", time.Time{}, time.Time{}, ledger.BucketTimeUnknown},
		{"old", at, time.Time{}, ledger.BucketNotDelivered}, // 세션의 첫 말이 교정이다
	} {
		if got := bucket(c.item, c.at, c.cut, del, reg); got != c.want {
			t.Errorf("%s %v = %s, 기대 %s", c.item, c.at, got, c.want)
		}
	}
}

// 이어진 세션의 기록에 같은 메시지가 함께 들어 있어도 사건은 한 번만 센다.
func TestAggregateCountsSharedMessageOnce(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mk := func(id string) *Session {
		return &Session{ID: id, Start: at, End: at, Judged: &ledger.SessionJudge{Version: 1, Events: []ledger.JudgedEvent{
			{UUID: "same", TS: formatTS(at), Kind: ledger.KindUserCorrection, Bucket: ledger.BucketUnregistered}}}}
	}
	r := Aggregate(Scanned{Sessions: []*Session{mk("a"), mk("b")}}, Options{Version: 1})
	if r.Total.Incidents != 1 || r.Total.Judged != 2 || r.Total.PerSession != 0.5 {
		t.Errorf("%+v", r.Total)
	}
}

// 예시 설정의 지시문은 코드의 기본 지시문과 같아야 한다.
func TestExampleConfigMatchesDefaults(t *testing.T) {
	b, err := os.ReadFile("../../config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	if err := os.WriteFile(home+"/config.yaml", b, 0o644); err != nil {
		t.Fatal(err)
	}
	c, err := config.Load(home)
	if err != nil {
		t.Fatal(err)
	}
	s := c.SessionJudge
	if len(s.Command) != 0 || strings.TrimSpace(s.Instruction) != config.DefaultSessionJudgeInstruction ||
		strings.TrimSpace(s.ConfirmInstruction) != config.DefaultSessionJudgeConfirmInstruction {
		t.Error("예시와 기본값이 다르다")
	}
}
