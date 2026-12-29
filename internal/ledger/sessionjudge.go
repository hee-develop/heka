package ledger

// SessionJudgeEvent 는 세션 판정 줄의 이벤트 이름이다.
const SessionJudgeEvent = "session_judge"

// 사건의 갈래다. 앞의 셋이 세 갈래이고, 나머지 둘은 어느 갈래인지 정하지 않은 것이다.
const (
	BucketDelivered    = "delivered"     // 전달됐는데 위반
	BucketNotDelivered = "not_delivered" // 있는데 전달 안 됨
	BucketUnregistered = "unregistered"  // 미등록
	BucketDisputed     = "disputed"      // 두 번 물은 답이 갈렸거나 기록에서 확인할 수 없음
	BucketTimeUnknown  = "time_unknown"  // 사건이나 등록의 시각을 모름
)

// 사건의 종류다.
const (
	KindUserCorrection = "user_correction" // 사용자가 에이전트의 잘못을 고쳐 줌
	KindRuleViolation  = "rule_violation"  // 알려진 규칙을 어김
)

// 전달된 필수 항목의 판정이다.
const (
	VerdictKept       = "kept"
	VerdictViolated   = "violated"
	VerdictNA         = "na"
	VerdictSplit      = "split"      // 항목의 답과 확인된 사건이 서로 맞지 않음
	VerdictUnanswered = "unanswered" // 판정 명령이 답하지 않음
)

// JudgedEvent 는 판정한 사건 하나다. 인용과 설명은 원장에 남기지 않는다.
type JudgedEvent struct {
	UUID   string `json:"uuid,omitempty"` // 세션 기록의 메시지 uuid
	TS     string `json:"ts,omitempty"`   // 그 메시지의 시각
	Kind   string `json:"kind,omitempty"`
	Bucket string `json:"bucket"`
	Item   string `json:"item,omitempty"` // 사건을 다루는 항목. 없으면 비고, 답이 갈린 사건에는 적지 않는다
}

// JudgedItem 은 전달된 필수 항목 하나의 판정이다.
type JudgedItem struct {
	ID      string `json:"id"`
	Verdict string `json:"verdict"`
}

// SessionJudge 는 세션 하나의 판정이다. 세션 id 를 Row.Session 이 아니라 여기에 두는 것은,
// 판정한 시각이 그 세션의 활동으로 세이지 않게 하려는 것이다.
type SessionJudge struct {
	Session string        `json:"session"`
	Agent   string        `json:"agent,omitempty"` // 비면 본체. 지금은 본체만 판정한다
	Version int           `json:"version"`
	Start   string        `json:"start"` // 세션 기록의 첫 토막과 마지막 토막의 시각
	End     string        `json:"end"`
	Calls   int           `json:"calls"`
	MS      int64         `json:"ms"`
	Failed  string        `json:"failed,omitempty"` // timeout|command|answer|search|write. 비면 성공
	Events  []JudgedEvent `json:"events"`
	Items   []JudgedItem  `json:"items"`
}
