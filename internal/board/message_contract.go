package board

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
)

// 메시지 계약 모드(#95·#102). jobs.json message_contract 로 정한다.
const (
	ContractWarn    = "warn"    // 빠진 항목을 메시지에 기록만 한다(기본)
	ContractEnforce = "enforce" // 필수 항목이 빠진 delegate·review·reply 는 보내지 않는다
	ContractOff     = "off"     // 검사·기록·채점을 하지 않는다
)

// 근거 수준(Message.Evidence)
const (
	EvidencePresent = "present" // EVIDENCE 블록에 파일·URL·커밋 SHA·명령(결과) 같은 구체 근거가 있다
	EvidenceWeak    = "weak"    // EVIDENCE 블록은 있지만 구체 근거가 없다(보드·이슈 ID만 인용 등)
	EvidenceMissing = "missing" // EVIDENCE 블록이 없다
)

// ErrContractMissing 은 enforce 모드에서 필수 항목이 빠진 메시지를 거절할 때 반환한다
var ErrContractMissing = errors.New("메시지 계약 필수 항목 누락")

// ErrMessageNotFound 는 reply_to 로 준 메시지가 보드에 없을 때 반환한다
var ErrMessageNotFound = errors.New("메시지를 찾을 수 없음")

var contractMode atomic.Value

// SetMessageContract 는 이 프로세스의 메시지 계약 모드를 정한다. 빈 값은 warn 이다.
func SetMessageContract(mode string) error {
	if mode == "" {
		mode = ContractWarn
	}
	if mode != ContractWarn && mode != ContractEnforce && mode != ContractOff {
		return fmt.Errorf("message_contract 는 %s·%s·%s 중 하나여야 합니다: %q", ContractWarn, ContractEnforce, ContractOff, mode)
	}
	contractMode.Store(mode)
	return nil
}

// MessageContract 는 현재 메시지 계약 모드를 돌려준다
func MessageContract() string {
	if v, ok := contractMode.Load().(string); ok && v != "" {
		return v
	}
	return ContractWarn
}

// ReplyScore 는 답 하나를 #102 의 4항목으로 채점한 결과다. 각 항목은 맞으면 true 다.
type ReplyScore struct {
	Answers    string `json:"answers,omitempty"` // 채점 기준으로 삼은 질문 메시지 ID
	Thread     bool   `json:"thread"`            // 질문과 같은 task_id 로 답했다
	Decision   bool   `json:"decision"`          // DECISION(결정) 줄이 있다
	Evidence   bool   `json:"evidence"`          // 구체 근거가 있는 EVIDENCE 블록이 있다
	Unverified bool   `json:"unverified"`        // UNVERIFIED(미확인) 줄이 있다
	Total      int    `json:"total"`
}

// String 은 "3/4 (thread decision evidence -unverified)" 꼴의 요약이다
func (s ReplyScore) String() string {
	mark := func(ok bool, name string) string {
		if ok {
			return name
		}
		return "-" + name
	}
	return fmt.Sprintf("%d/4 (%s %s %s %s)", s.Total,
		mark(s.Thread, "thread"), mark(s.Decision, "decision"), mark(s.Evidence, "evidence"), mark(s.Unverified, "unverified"))
}

// 줄 맨 앞(머리표·번호·굵게 표시 허용)의 이름표를 찾는다. 한글은 \b 가 듣지 않아 이름표 뒤 문자로 끝을 본다.
func labelRe(names string) *regexp.Regexp {
	return regexp.MustCompile(`(?im)^[ \t>#*_\-\d.)\[\]]*(?:` + names + `)[ \t*_]*(?:[-\d]*)[ \t*_]*(?:[:：(]|$)`)
}

// answerLabelRe 는 답 이름표(EVIDENCE·UNVERIFIED·DECISION)를 찾는다. 줄 맨 앞 머리말 꼴과,
// 문장 중간이라도 콜론이 바로 붙은 꼴("… 했습니다. EVIDENCE: …", #102 실측 A)을 함께 받는다.
func answerLabelRe(names string) *regexp.Regexp {
	return regexp.MustCompile(labelRe(names).String() + `|(?i)(?:^|[^\p{L}\p{N}_])(?:` + names + `)[ \t*_]*(?:-\d+)?[ \t*_]*[:：]`)
}

var (
	reGoal       = labelRe(`목표|goal`)
	reSources    = labelRe(`근거 ?자료|근거|자료|sources?|evidence`)
	reAsk        = labelRe(`범위|할 ?일|물을 ?것|질문|선택지|요청|scope|ask|tasks?|options?`)
	reConstraint = labelRe(`제약|금지 ?구역|금지|constraints?|forbidden`)
	reFormat     = labelRe(`답 ?형식|보고 ?형식|응답 ?형식|reply ?format|report ?format|format`)
	reEvidence   = answerLabelRe(`evidence|근거`)
	reUnverified = answerLabelRe(`unverified|미확인`)
	reDecision   = answerLabelRe(`decision|결정`)
	// 구체 근거: 확장자 있는 파일(:줄 선택), URL, 백틱 명령, 명령 결과(key=value). 커밋 SHA 는 hasCommitSHA 가 본다.
	// 보드 메시지·작업 ID(msg-·task-)와 이슈 번호만 있으면 받은 사실을 옮긴 것이라 구체 근거로 보지 않는다(#102 실측 A).
	reConcrete = regexp.MustCompile(`[\w-]+\.(?:go|py|ts|tsx|js|jsx|mjs|md|json|jsonl|ya?ml|toml|sh|rs|java|kt|sql|html|css|txt|log|conf|env)\b|https?://\S+|` + "`[^`\n]+`" + `|[\w)\]]=[\w.-]+`)
	reHexToken = regexp.MustCompile(`(?:^|[^\w-])([0-9a-f]{7,40})\b`)
)

// hasCommitSHA 는 커밋 SHA 로 보이는 토큰(16진 7~40자, 숫자·문자 섞임, msg-·task- 접두 없음)이 있는지 본다
func hasCommitSHA(s string) bool {
	for _, m := range reHexToken.FindAllStringSubmatch(s, -1) {
		tok := m[1]
		if strings.ContainsAny(tok, "0123456789") && strings.ContainsAny(tok, "abcdef") {
			return true
		}
	}
	return false
}

// looksLikeQuestion 은 질문 항목(목표·근거 자료·물을 것·제약·답 형식)을 모두 갖춘 메시지인지 본다.
// review intent 로 보낸 판단 요청(#102 실측 B 질문)처럼 답이 아니라 질문인 메시지를 가린다.
func looksLikeQuestion(content string) bool {
	for _, it := range questionItems {
		if !it.re.MatchString(content) {
			return false
		}
	}
	return true
}

// questionItems 는 질문(delegate)의 필수 항목과 검사식이다(#102 할 일 1)
var questionItems = []struct {
	name string
	re   *regexp.Regexp
}{
	{"goal", reGoal}, {"sources", reSources}, {"ask", reAsk}, {"constraints", reConstraint}, {"reply_format", reFormat},
}

// isAnswerIntent 는 근거 블록을 요구하는 답 intent 인지 알려 준다
func isAnswerIntent(intent string) bool { return intent == "review" || intent == "reply" }

// CheckMessageContract 는 intent 에 맞는 필수 항목 가운데 빠진 것을 돌려준다.
// delegate 는 질문 항목(goal·sources·ask·constraints·reply_format),
// review·reply 는 답 항목(evidence·unverified)을 본다. chat·sync 는 권장만이라 검사하지 않는다.
// 보드 맥락이 필요한 thread·decision 은 PrepareSend·기록 시점의 contractMissing 이 더한다.
func CheckMessageContract(intent, content string) []string {
	var missing []string
	switch {
	case intent == "delegate" || intent == "":
		for _, it := range questionItems {
			if !it.re.MatchString(content) {
				missing = append(missing, it.name)
			}
		}
	case isAnswerIntent(intent):
		if intent == "review" && looksLikeQuestion(content) {
			return nil // 리뷰 요청(질문)으로 보낸 review 는 질문 계약을 갖췄으면 통과다
		}
		if EvidenceLevel(content) != EvidencePresent {
			missing = append(missing, "evidence")
		}
		if !reUnverified.MatchString(content) {
			missing = append(missing, "unverified")
		}
	}
	return missing
}

// EvidenceLevel 은 본문의 EVIDENCE 블록이 있는지, 구체 근거를 담는지 판정한다(#95 할 일 1)
func EvidenceLevel(content string) string {
	loc := reEvidence.FindStringIndex(content)
	if loc == nil {
		return EvidenceMissing
	}
	block := content[loc[1]:]
	// 다음 이름표(UNVERIFIED·DECISION) 앞까지를 근거 블록으로 본다
	for _, re := range []*regexp.Regexp{reUnverified, reDecision} {
		if next := re.FindStringIndex(block); next != nil {
			block = block[:next[0]]
		}
	}
	if reConcrete.MatchString(block) || hasCommitSHA(block) {
		return EvidencePresent
	}
	return EvidenceWeak
}

// annotateMessage 는 계약 모드에 따라 메시지에 근거 수준·누락 항목·답 점수를 기록한다.
// st 는 아직 msg 를 담기 전 상태여야 한다(질문을 찾을 때 답 자신을 보지 않게).
func annotateMessage(st *boardState, msg *Message) {
	if MessageContract() == ContractOff {
		return
	}
	msg.ContractMissing = contractMissing(st.Messages, *msg)
	if !isAnswer(*msg) {
		return
	}
	msg.Evidence = EvidenceLevel(msg.Content)
	s := scoreReply(st.Messages, *msg)
	msg.Score = &s
}

// isAnswer 는 채점·스레드 검사를 받는 답인지 알려 준다. 질문 꼴 review(판단 요청)는 답이 아니다.
func isAnswer(m Message) bool {
	return isAnswerIntent(m.Intent) && !(m.Intent == "review" && looksLikeQuestion(m.Content))
}

// contractMissing 은 본문 검사(CheckMessageContract)에 보드 맥락이 필요한 답 항목을 더한다(#102·#118):
// thread — 상대가 나에게 보낸 질문과 같은 작업(또는 reply_to)에 잇지 않았다.
// decision — 질문이 DECISION 을 요구했는데 답에 DECISION 줄이 없다.
func contractMissing(prev []Message, msg Message) []string {
	missing := CheckMessageContract(msg.Intent, msg.Content)
	if !isAnswer(msg) {
		return missing
	}
	s := scoreReply(prev, msg)
	if !s.Thread {
		missing = append(missing, "thread")
	}
	if q, ok := findMessage(prev, s.Answers); ok && reDecision.MatchString(q.Content) && !s.Decision {
		missing = append(missing, "decision")
	}
	return missing
}

// ErrReplyNotAddressed 는 나에게 온 메시지가 아닌 것에 reply_to 로 답을 이으려 할 때 반환한다(#118)
var ErrReplyNotAddressed = errors.New("reply_to 는 나에게 온 메시지에만 이을 수 있음")

// OperatorAgent 는 사람 운영자다. 운영자는 보드의 어느 메시지에도 답을 이을 수 있다(받는 사람은 원 발신자로 고정).
const OperatorAgent = "user"

// checkReplyDirection 은 reply_to 답의 방향을 검사하고 받는 사람을 정한다(#118).
// 답하는 사람은 원 메시지의 수신자여야 하고(운영자 user 는 예외), 받는 사람은 원 발신자다.
// 자기 메시지에 답을 잇는 것은 운영자도 허용하지 않는다.
func checkReplyDirection(orig Message, from, to string) (string, error) {
	switch {
	case orig.FromAgent == from:
		return "", fmt.Errorf("reply_to %s: 자기 메시지에는 답을 이을 수 없음: %w", orig.MessageID, ErrReplyNotAddressed)
	case orig.ToAgent != from && from != OperatorAgent:
		return "", fmt.Errorf("reply_to %s 의 수신자는 %s 인데 %s 가 답함: %w", orig.MessageID, orig.ToAgent, from, ErrReplyNotAddressed)
	case to != "" && to != orig.FromAgent:
		return "", fmt.Errorf("reply_to %s 의 답은 원 발신자 %s 에게만 보낼 수 있음(받는 사람 %s): %w", orig.MessageID, orig.FromAgent, to, ErrReplyNotAddressed)
	}
	return orig.FromAgent, nil
}

// SendPlan 은 보내기 전에 정한 받는 사람·작업과 계약 누락 항목이다
type SendPlan struct {
	To      string
	TaskID  string
	Missing []string
}

// PrepareSend 는 메시지를 기록하지 않고 받는 사람·작업을 정하고 계약 누락 항목을 계산한다.
// enforce 모드에서 보내기 전에 거절할지 판단하는 데 쓴다. reply_to 가 있으면 방향과 task_id 일치를 검사한다.
func (b *Board) PrepareSend(from, to, intent, content, taskID, replyTo string) (SendPlan, error) {
	plan := SendPlan{To: to, TaskID: taskID}
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		if replyTo != "" {
			orig, ok := findMessage(st.Messages, replyTo)
			if !ok {
				return fmt.Errorf("reply_to %s: %w", replyTo, ErrMessageNotFound)
			}
			if taskID != "" && taskID != orig.TaskID {
				return fmt.Errorf("task_id %s 와 reply_to %s 의 task_id %s 가 다릅니다", taskID, replyTo, orig.TaskID)
			}
			if plan.To, err = checkReplyDirection(orig, from, to); err != nil {
				return err
			}
			plan.TaskID = orig.TaskID
		}
		plan.Missing = contractMissing(st.Messages, Message{
			TaskID: plan.TaskID, FromAgent: from, ToAgent: plan.To, Intent: intent, Content: content, ReplyTo: replyTo,
		})
		return nil
	})
	return plan, err
}

// scoreReply 는 답을 #102 의 4항목으로 채점한다. 질문은 reply_to 가 있으면 그 메시지,
// 없으면 같은 task_id 에서 상대가 나에게 보낸 마지막 메시지다. 없으면 thread 는 0 점이다.
func scoreReply(prev []Message, reply Message) ReplyScore {
	s := ReplyScore{
		Decision:   reDecision.MatchString(reply.Content),
		Evidence:   EvidenceLevel(reply.Content) == EvidencePresent,
		Unverified: reUnverified.MatchString(reply.Content),
	}
	for i := len(prev) - 1; i >= 0; i-- {
		q := prev[i]
		if reply.ReplyTo != "" {
			if q.MessageID == reply.ReplyTo {
				s.Answers, s.Thread = q.MessageID, q.TaskID == reply.TaskID
				break
			}
			continue
		}
		if q.FromAgent == reply.ToAgent && q.ToAgent == reply.FromAgent && q.TaskID == reply.TaskID {
			s.Answers, s.Thread = q.MessageID, true
			break
		}
	}
	for _, ok := range []bool{s.Thread, s.Decision, s.Evidence, s.Unverified} {
		if ok {
			s.Total++
		}
	}
	return s
}

// SendReply 는 replyTo 메시지의 task_id 를 이어 받아 답을 기록한다(#95 보강: reply 스레드).
// 원 메시지가 없으면 ErrMessageNotFound, 방향이 맞지 않으면 ErrReplyNotAddressed 다(#118).
func (b *Board) SendReply(fromAgent, toAgent, content, intent, replyTo string) (Message, error) {
	if intent == "" {
		intent = "reply"
	}
	var msg Message
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		orig, ok := findMessage(st.Messages, replyTo)
		if !ok {
			return fmt.Errorf("reply_to %s: %w", replyTo, ErrMessageNotFound)
		}
		if toAgent, err = checkReplyDirection(orig, fromAgent, toAgent); err != nil {
			return err
		}
		state := "submitted"
		if intent == "reply" {
			state = "working"
		}
		msg, err = addMessageReply(&st, fromAgent, toAgent, content, intent, orig.TaskID, state, "", replyTo)
		if err != nil {
			return err
		}
		return b.save(st)
	})
	return msg, err
}

// LookupMessage 는 message_id 로 메시지를 찾는다
func (b *Board) LookupMessage(id string) (Message, error) {
	var out Message
	err := b.withLock(func() error {
		st, err := b.load()
		if err != nil {
			return err
		}
		m, ok := findMessage(st.Messages, id)
		if !ok {
			return fmt.Errorf("%s: %w", id, ErrMessageNotFound)
		}
		out = m
		return nil
	})
	return out, err
}

func findMessage(msgs []Message, id string) (Message, bool) {
	if strings.TrimSpace(id) == "" {
		return Message{}, false
	}
	for _, m := range msgs {
		if m.MessageID == id {
			return m, true
		}
	}
	return Message{}, false
}
