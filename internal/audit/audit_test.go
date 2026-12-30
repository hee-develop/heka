package audit

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hee-develop/heka/internal/claudecode"
	"github.com/hee-develop/heka/internal/config"
	"github.com/hee-develop/heka/internal/item"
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
	}, []EvidenceEvent{ev(ledger.BucketDelivered, "a-both"), ev(ledger.BucketDelivered, "c-only-ev"), ev(ledger.BucketDisputed, "b-only-ans")}, func(id string) string { return id })
	want := "[{a-both violated} {b-only-ans split} {c-only-ev split} {d-kept kept} {e-na na} {f-missing unanswered}]"
	if fmt.Sprint(got) != want {
		t.Errorf("got  %v\nwant %s", got, want)
	}
}

func TestClassify(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	reg := registry{exact: map[string]time.Time{"old": at.Add(-time.Hour), "new": at.Add(time.Hour)},
		by: map[string]time.Time{"committed": at.Add(-time.Hour), "late-commit": at.Add(time.Hour)}}
	del := map[string][]delivery{"old": {{at: at.Add(2 * time.Minute), hash: "b"}, {at: at, hash: "a"}}}
	act := func(d time.Duration) *claudecode.Entry { return &claudecode.Entry{Time: at.Add(d), Began: at.Add(d)} }
	for _, c := range []struct {
		item string
		act  *claudecode.Entry
		n    int
		want string
	}{
		{"old", act(0), 1, "not_delivered  false"}, // 같은 시각의 전달은 앞선 전달이 아니다
		{"old", act(time.Minute), 1, "delivered  true"},
		{"old", act(time.Hour), 1, "delivered  false"}, // 견주는 것은 마지막으로 전달한 글이다
		{"new", act(0), 1, "unregistered registered_later false"},
		{"committed", act(0), 1, "not_delivered  false"},
		{"late-commit", act(0), 1, "time_unknown no_registration false"}, // 커밋이 늦었을 뿐일 수 있다
		{"nowhere", act(0), 1, "time_unknown no_registration false"},
		{"old", nil, 1, "time_unknown no_action false"},
		{"old", &claudecode.Entry{}, 1, "time_unknown no_action false"},
		{"", nil, 0, "time_unknown no_action false"},
		{"", act(0), 0, "unregistered no_candidate false"},
		{"", act(0), 3, "unregistered none_matched false"},
	} {
		var it *item.Item
		if c.item != "" {
			it = &item.Item{ID: c.item, Hash: "b"}
		}
		b, why, ch := classify(it, c.act, c.n, del, reg)
		if got := b + " " + why + " " + fmt.Sprint(ch); got != c.want {
			t.Errorf("%s %+v = %s, 기대 %s", c.item, c.act, got, c.want)
		}
	}
	// 조회로 받은 항목은 결과에 적힌 주입문의 첫 줄로 견준다.
	it := &item.Item{Text: "첫 줄\n둘째 줄", Hash: "b"}
	if (delivery{text: "첫 줄"}).changed(it) || !(delivery{text: "옛 글"}).changed(it) || (delivery{}).changed(it) {
		t.Error("조회로 받은 항목의 바뀜")
	}
}

var testDays = map[string]bool{"2026-12-01": true}

// 이어진 세션이 함께 가진 메시지의 사건은 더 늦게 판정한 세션의 것만 센다. 따로 난 사건은 모두 센다.
func TestAggregateKeepsLaterJudgedSession(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mk := func(id string, judged int, evs ...ledger.JudgedEvent) *Session {
		return &Session{ID: id, Start: at, End: at, JudgedAt: at.Add(time.Duration(judged) * time.Hour), days: testDays,
			Judged: &ledger.SessionJudge{Version: 1, Events: evs}}
	}
	e := func(uuid, action, bucket string) ledger.JudgedEvent {
		return ledger.JudgedEvent{UUID: uuid, Action: action, TS: formatTS(at), Kind: ledger.KindUserCorrection, Bucket: bucket}
	}
	r := Aggregate(Scanned{Range: Range{Loc: time.UTC}, Sessions: []*Session{
		mk("late", 2, e("u", "a", ledger.BucketDelivered), e("u", "a", ledger.BucketUnregistered)),
		mk("early", 1, e("u", "a", ledger.BucketNotDelivered), e("u", "other", ledger.BucketNotDelivered), e("x", "y", ledger.BucketNotDelivered)),
	}}, Options{Version: 1})
	if tot := r.Total; tot.Delivered != 1 || tot.Unregistered != 1 || tot.NotDelivered != 1 || tot.Judged != 2 {
		t.Errorf("%+v", tot)
	}
}

// 불일치는 확인되지 않은 것이라, 늦게 판정한 세션의 것이라도 다른 세션의 확인된 사건을 가리지 않는다.
func TestDisputedDoesNotHideConfirmedIncident(t *testing.T) {
	at := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	mk := func(judged int, bucket string) *Session {
		return &Session{Start: at, End: at, JudgedAt: at.Add(time.Duration(judged) * time.Hour), days: testDays, Judged: &ledger.SessionJudge{Version: 1,
			Events: []ledger.JudgedEvent{{UUID: "u", Action: "a", TS: formatTS(at), Kind: ledger.KindUserCorrection, Bucket: bucket}}}}
	}
	for _, c := range []struct{ early, late, want string }{
		{ledger.BucketDelivered, ledger.BucketDisputed, "1 0"},
		{ledger.BucketDisputed, ledger.BucketDelivered, "1 0"},
		{ledger.BucketDisputed, ledger.BucketDisputed, "0 1"}, // 둘 다 불일치면 한 번만 센다
	} {
		r := Aggregate(Scanned{Range: Range{Loc: time.UTC}, Sessions: []*Session{mk(1, c.early), mk(2, c.late)}}, Options{Version: 1})
		if got := fmt.Sprint(r.Total.Incidents, r.Total.Disputed); got != c.want {
			t.Errorf("%s 뒤 %s: %s, 기대 %s", c.early, c.late, got, c.want)
		}
	}
}

func TestDisputedRateWarns(t *testing.T) {
	mk := func(disputed int) Report {
		j := &ledger.SessionJudge{Version: 1}
		for i := range 10 {
			b := ledger.BucketUnregistered
			if i < disputed {
				b = ledger.BucketDisputed
			}
			j.Events = append(j.Events, ledger.JudgedEvent{UUID: fmt.Sprint(i), TS: "2026-12-01T10:00:00.000Z", Kind: ledger.KindRuleViolation, Bucket: b})
		}
		return Aggregate(Scanned{Range: Range{Loc: time.UTC}, Sessions: []*Session{{Judged: j, days: testDays}}}, Options{Version: 1})
	}
	if r := mk(3); r.Total.DisputedRate != 30 || len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "갈린 비율") {
		t.Errorf("30%%: %d %v", r.Total.DisputedRate, r.Warnings)
	}
	if r := mk(2); len(r.Warnings) != 0 {
		t.Errorf("20%%: %v", r.Warnings)
	}
}

func TestLockIsExclusive(t *testing.T) {
	home := t.TempDir()
	release, err := Lock(home)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(home); !errors.Is(err, ErrRunning) {
		t.Errorf("둘째 잠금 = %v", err)
	}
	release()
	again, err := Lock(home)
	if err != nil {
		t.Fatal("풀린 뒤에도 잡지 못함:", err)
	}
	again()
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
	if len(s.Command) != 0 || s.Version != config.DefaultSessionJudgeVersion || strings.TrimSpace(s.Instruction) != config.DefaultSessionJudgeInstruction ||
		strings.TrimSpace(s.ConfirmInstruction) != config.DefaultSessionJudgeConfirmInstruction {
		t.Error("예시와 기본값이 다르다")
	}
}
