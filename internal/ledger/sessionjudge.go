package ledger

// SessionJudgeEvent 는 세션 판정 줄의 이벤트 이름이다.
const SessionJudgeEvent = "session_judge"

// 사건의 갈래다. 앞의 셋이 세 갈래이고, 나머지 둘은 어느 갈래인지 정하지 않은 것이다.
const (
	BucketDelivered    = "delivered"     // 전달됐는데 위반
	BucketNotDelivered = "not_delivered" // 있는데 전달 안 됨
	BucketUnregistered = "unregistered"  // 미등록
	BucketDisputed     = "disputed"      // 두 번 물은 답이 갈렸거나 기록에서 확인할 수 없음
	BucketTimeUnknown  = "time_unknown"  // 기준 모름: 잘못한 행동이 어느 것인지, 또는 항목이 언제 등록됐는지 모름
)

// 갈래의 까닭이다. 같은 갈래 안에서 따로 세야 하는 것만 적는다.
const (
	WhyNoAction        = "no_action"        // 기준 모름: 판정이 잘못한 행동을 가리키지 못함
	WhyNoRegistration  = "no_registration"  // 기준 모름: 항목의 등록 시각을 알 수 없음
	WhyNoCandidate     = "no_candidate"     // 미등록: 견줄 후보가 하나도 없었음
	WhyNoneMatched     = "none_matched"     // 미등록: 후보가 있었으나 모두 아니라고 함
	WhyFirstMissed     = "first_missed"     // 불일치: 1차가 보고도 "없음"이라 한 전달된 항목을 2차가 고름
	WhyRegisteredLater = "registered_later" // 미등록: 다루는 항목이 그 행동 뒤에 등록됨
	WhyBadRef          = "bad_ref"          // 불일치: 1차가 적은 자리나 종류를 기록에서 확인할 수 없음
	WhyUnseenBasis     = "unseen_basis"     // 불일치: 1차가 에이전트가 보지 못한 말(버려진 가지나 행동 뒤의 것)을 근거로 삼음
	WhyBadAnswer       = "bad_answer"       // 불일치: 2차가 목록에 없는 항목을 고름
	WhyNotReal         = "not_real"         // 불일치: 2차가 사건이 아니라고 함
	WhyNotApplicable   = "not_applicable"   // 불일치: 1차가 고른 항목을 2차가 적용 대상이 아니라고 함. 무엇 때문인지는 NotApplied 다
	WhyItemDenied      = "item_denied"      // 불일치: 1차가 고른 항목을 2차가 다루지 않는다고 함
	WhyOtherItem       = "other_item"       // 불일치: 2차가 다른 항목을 고름
)

// 항목을 적용 대상이 아니라고 본 까닭(NotApplied)이다.
const (
	ScopeModel  = "model"
	ScopeAgent  = "agent" // 본체나 서브에이전트 같은 역할
	ScopeRepo   = "repo"
	ScopeAction = "action"
	ScopePath   = "path"
	ScopeOther  = "other"
)

// NotAppliedScopes 는 NotApplied 의 값 전부다. 2차가 다른 값을 적으면 ScopeOther 로 둔다.
var NotAppliedScopes = []string{ScopeModel, ScopeAgent, ScopeRepo, ScopeAction, ScopePath, ScopeOther}

// 1차가 고른 항목을 무효로 본 까닭이다. 이때는 2차의 답을 그대로 쓴다.
const (
	VoidRegisteredLater = "registered_later" // 그 행동 뒤에 등록된 항목
	VoidRemovedEarlier  = "removed_earlier"  // 그 행동 전에 지워진 항목
	VoidNotApplicable   = "not_applicable"   // 범위·저장소·에이전트 조건이 맞지 않는 항목
)

// 2차의 후보 목록(ItemList)이다.
const (
	ListThen    = "then"    // 그때 있던(등록 시각 모름 포함), 지금도 있는 항목
	ListRemoved = "removed" // 그때 있었고 지금은 지워진 항목
	ListLater   = "later"   // 그 행동 뒤에 등록된 항목
)

// 항목이 후보 목록에 든 까닭(ItemVia)이다.
const (
	ViaDelivered = "delivered" // 그 세션에 전달됨
	ViaAbout     = "about"     // 주제어가 맞음
	ViaWords     = "words"     // 낱말 점수. 이것에만 상한이 걸린다
)

// 지워진 항목의 내용이 어떻게 됐는가다.
const (
	RemovedMerged   = "merged"   // 다른 항목에 합쳐져 살아 있음
	RemovedReplaced = "replaced" // 검토에서 버려지고 다른 항목이 남음. 내용이 틀려서 버린 것일 수 있다
	RemovedUnknown  = "unknown"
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
// 사건은 "잘못한 행동과 그것을 다루는 항목"으로 가린다. 둘이 같으면 위반과 교정으로 함께 잡혀도 한 건이다.
type JudgedEvent struct {
	UUID           string   `json:"uuid,omitempty"`   // 사건이 드러난 자리의 메시지 uuid. 교정이면 사용자의 메시지다
	Action         string   `json:"action,omitempty"` // 잘못한 응답이나 도구 호출의 uuid
	TS             string   `json:"ts,omitempty"`     // 잘못한 행동의 시각. 그것을 모르면 드러난 자리의 시각
	Kind           string   `json:"kind,omitempty"`
	Bucket         string   `json:"bucket"`
	Why            string   `json:"why,omitempty"`
	NotApplied     string   `json:"not_applied,omitempty"`      // 불일치인데, 2차가 1차의 항목을 무엇 때문에 적용 대상이 아니라고 보았는가
	Item           string   `json:"item,omitempty"`             // 사건을 다루는 항목. 없으면 비고, 답이 갈린 사건에는 적지 않는다
	Picks          []string `json:"picks,omitempty"`            // 불일치에서 1차와 2차가 고른 항목들
	ItemList       string   `json:"item_list,omitempty"`        // Item 이 있을 때, 2차가 고른 항목이 든 후보 목록(List 값). 합쳐진 짝에서는 Item 이 아니라 2차가 고른 쪽의 것이다
	ItemVia        string   `json:"item_via,omitempty"`         // 그 항목이 목록에 든 까닭(Via 값). 여럿이면 전달됨, 주제어, 낱말 점수의 순으로 앞의 것. 전달됨은 세션 전체의 전달이며 행동 뒤의 전달도 든다
	ItemRank       int      `json:"item_rank,omitempty"`        // 낱말 점수로 든 것이면 그 목록의 낱말 후보 가운데 순번(1부터). 조건이 맞지 않는 항목은 세지 않는다
	ItemLimit      int      `json:"item_limit,omitempty"`       // 낱말 점수로 든 것이면 그때 그 목록의 낱말 후보 상한
	Model          string   `json:"model,omitempty"`            // 잘못한 행동을 한 본체의 모델. 모르면 비고, 이 칸이 없던 때의 줄도 빈다
	AlsoViolation  bool     `json:"also_violation,omitempty"`   // 교정인데 위반으로도 잡힘
	FirstVoid      string   `json:"first_void,omitempty"`       // 1차의 항목 선택을 무효로 본 까닭
	Unfit          int      `json:"unfit_candidates,omitempty"` // 조건이 맞지 않아 2차 후보에서 뺀 항목의 수
	ThenCut        int      `json:"then_cut,omitempty"`         // 낱말로만 잡힌 후보 가운데 상한에 걸려 2차에 넣지 못한 수: 그때 있던(시각 모름 포함), 지금도 있는 항목
	RemovedCut     int      `json:"removed_cut,omitempty"`      // 같은 수: 그때 있던, 지금은 지워진 항목
	LaterCut       int      `json:"later_cut,omitempty"`        // 같은 수: 그 행동 뒤에 등록된 항목
	LateAction     bool     `json:"late_action,omitempty"`      // 교정을 보낸 뒤에 시작한 행동을 1차가 가리켜, 행동을 모르는 것으로 둠
	UnseenAction   bool     `json:"unseen_action,omitempty"`    // 1차가 다른 가지의 행동을 가리켜, 행동을 모르는 것으로 둠
	UnseenDelivery bool     `json:"unseen_delivery,omitempty"`  // 항목이 되감아 버린 가지에서만 전달돼, 전달된 것으로 세지 않음
	Removed        string   `json:"item_removed,omitempty"`     // 사건을 다루는 항목이 판정할 때 이미 지워져 있었으면 그 내용이 어떻게 됐는가(Removed 값). 있으면 빈 값
	LookupOnly     bool     `json:"lookup_only,omitempty"`      // 전달됐는데 위반인데, 훅이 넣은 적 없이 에이전트가 조회로만 봄
	ItemChanged    bool     `json:"item_changed,omitempty"`     // 전달한 뒤에 항목 파일이 바뀜. 전달한 글이 지금 글과 다를 수 있다
}

// JudgedItem 은 전달된 필수 항목 하나의 판정이다.
type JudgedItem struct {
	ID      string `json:"id"`
	Verdict string `json:"verdict"`
}

// SessionJudge 는 세션 하나의 판정이다. 세션 id 를 Row.Session 이 아니라 여기에 두는 것은,
// 판정한 시각이 그 세션의 활동으로 세이지 않게 하려는 것이다.
type SessionJudge struct {
	Session   string        `json:"session"`
	Agent     string        `json:"agent,omitempty"` // 비면 본체. 지금은 본체만 판정한다
	Version   int           `json:"version"`
	Start     string        `json:"start"` // 세션 기록의 첫 토막과 마지막 토막의 시각
	End       string        `json:"end"`
	Chars     int           `json:"chars"` // 세션 기록의 글자 수
	Calls     int           `json:"calls"`
	MS        int64         `json:"ms"`
	Failed    string        `json:"failed,omitempty"`       // timeout|command|answer|search|write|read. 비면 성공. read 는 세션 기록을 읽지 못해 묻지도 못한 것이다
	NoHistory bool          `json:"no_history,omitempty"`   // 데이터 폴더의 git 이력을 읽지 못해 지워진 항목 없이 판정함
	Lost      int           `json:"removed_lost,omitempty"` // 옛 글을 찾지 못해 후보에서 빠진 지워진 항목의 수
	Models    []string      `json:"models,omitempty"`       // 본체의 모델들. 이 칸이 없던 때의 줄은 빈다
	Events    []JudgedEvent `json:"events"`
	Items     []JudgedItem  `json:"items"`
}
