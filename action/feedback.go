package action

import (
	"regexp"
	"strings"
)

// FeedbackReview contains review hints, never verified observations. Topic and
// Decision are from a closed vocabulary; neither contains transcript fragments.
type FeedbackReview struct {
	Label      string
	Topic      string
	Decision   string
	Approval   bool
	Constraint bool
}

// ClassifyFeedback estimates the meaning of a follow-up, not whether a rule
// applied or a mistake recurred. A correction label still needs human review.
func ClassifyFeedback(previousReply, request string) string {
	return ReviewFeedback(previousReply, request).Label
}

var (
	feedbackNoise      = regexp.MustCompile(`(?i)^(?:<|# (?:agents\.md|context from my ide)|/\w|fix:|@coderabbitai|greptile review|copilot review|this session is being continued|\[request interrupted)`)
	feedbackQuote      = regexp.MustCompile("(?m)^\\s*>|```|`[^`]*\\s[^`]*`|[\"“”‘「」]|(?:^|\\s)'[^']+'")
	chatPreference     = regexp.MustCompile(`\b(?:answer|reply|respond|speak|write) (?:only )?in \w+|\b(?:your )?(?:tone of voice|reply style|response style|speaking style)|\b(?:shorter|concise|brief) (?:replies|answers)|(?:한국어|한글|영어|일본어)로|말투|존댓말|반말|(?:답변|응답|대답).{0,8}(?:짧게|간결하게)`)
	neutralApproval    = regexp.MustCompile(`^(?:ok(?:ay)?|yes|approved|lgtm|looks good(?: to me)?|sounds good|thanks?(?: you)?|go ahead|proceed|continue|좋아(?:요)?|네|응|그래|알겠어|고마워|승인|진행(?:해|해줘|하세요)?|ㅇㅋ|ㅇㅇ)(?:[,.! ]+(?:go ahead|proceed|continue|thanks|진행해(?:줘)?|계속해))?$`)
	feedbackTask       = regexp.MustCompile(`^(?:please )?(?:check|run|show|find|list|explain|review|inspect|read|translate|search|summarize)\b|(?:확인|검토|설명|실행|찾아|번역|요약)(?:해|해줘|해 줘|해주세요|줘|봐|해봐)?$`)
	feedbackPraise     = regexp.MustCompile(`\b(?:great|good|nice|excellent) (?:job|work|call|fix|choice|catch|decision|move)\b|\b(?:well done|nicely done|exactly (?:right|what (?:i|we) (?:wanted|needed))|right (?:call|choice|decision))\b|잘(?:했|하셨|했다|\s*(?:제거|없앴|지웠|뺐|고쳤|처리|해줬|해 주셨))|좋은 (?:판단|선택|결정)|(?:제거|삭제|수정|유지).{0,8}(?:좋았|좋네|잘됐)`)
	feedbackException  = regexp.MustCompile(`\b(?:this time|in this case|just this once|exception|on purpose|intentionally|deliberately|for (?:backward |backwards |external )?compatibility)\b|이번(?:에는|만|엔|의 경우)|이 경우|예외|의도적|일부러|호환(?:성)?(?:을|를)? 위해`)
	feedbackConstraint = regexp.MustCompile(`\b(?:change of plan|changed (?:my|our) mind|new (?:constraint|requirement)|one more (?:constraint|requirement)|instead|no longer (?:need|required)|(?:not|no) (?:longer )?required|actually[ ,]+(?:we |i )?(?:need|keep|remove|drop|use|don't))\b|추가 (?:조건|제약|요구)|(?:조건|요구사항|결정|방침).{0,8}(?:변경|바[꿔뀌])|(?:호환|유지|지원).{0,16}(?:필요 없|필요없|불필요|안 해도|안해도|깨도)|대신`)
	feedbackAmbiguous  = regexp.MustCompile(`\?|\b(?:maybe|perhaps|not sure|might|if|unless|not a (?:good|great)|not (?:good|great)|not an exception|but|however)\b|아마|글쎄|잘 모르|그런데|애매|아닌가|잘못한 게 아|잘한 게 아|하지만|했지만|예외가 아`)
	feedbackReverse    = regexp.MustCompile(`\b(?:revert|undo|roll back|you (?:missed|forgot|broke|ignored)|that's wrong|that is wrong|not what i asked)\b|되돌려|원복|잘못했|잘못됐|틀렸|아니[, ]|누락했|빠졌`)
	removeRequest      = regexp.MustCompile(`\b(?:remove|delete|drop|eliminate|strip|take out|do not add|don't add|avoid|skip)\b|(?:제거|삭제)(?:해|하|좀)|없애|빼(?:줘|자|라|세요|$)|지워|추가하지 마|넣지 마|만들지 마|필요 ?없|불필요`)
	keepRequest        = regexp.MustCompile(`\b(?:keep|retain|preserve|restore|add|include|bring back|need|needed|required|repeat|re-run|rerun|don't remove|do not remove)\b|유지(?:해|하)|남겨|추가해|넣어|살려|필요(?:해|하|합)|반복|재실행|제거하지 마|삭제하지 마`)
	removedReply       = regexp.MustCompile(`\b(?:removed|deleted|dropped|eliminated|stripped|skipped|reverted)\b|(?:제거|삭제|생략)(?:했|하였|완료|했습니다|함)|없앴|뺐|지웠`)
	keptReply          = regexp.MustCompile(`\b(?:added|introduced|reintroduced|included|kept|retained|preserved|restored|created|implemented|wrapped|built)\b|(?:추가|도입|유지|복원|구현|생성)(?:했|하였|완료|함)|남겼|넣었|만들었`)
	unsettledReply     = regexp.MustCompile(`\?|\b(?:didn't|did not|haven't|have not|not yet|couldn't|failed to|should|would|plan to|will)\b|하지 않았|하지 못|안 했|못 했|할 예정|할까요`)
)

// Match the same engineering concern across paraphrases and languages. An
// unrelated test request mentioning a wrapper is not evidence about its design.
var feedbackTopics = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{"abstraction", regexp.MustCompile(`\b(?:wrappers?|layer|layers|abstractions?|indirection|interfaces?|adapters?|pass[- ]through)\b|wrapper|래퍼|랩퍼|추상화|계층|인터페이스`)},
	{"compatibility", regexp.MustCompile(`compatib|legacy|backward|public api|호환|기존 계약|하위 지원`)},
	{"dependencies", regexp.MustCompile(`dependenc|library|libraries|package|의존|라이브러리|패키지`)},
	{"verification", regexp.MustCompile(`\b(?:tests?|testing|checks?|validation|benchmark|lint)\b|테스트|검증|벤치마크`)},
}

func feedbackTopic(text string) string {
	for _, topic := range feedbackTopics {
		if topic.pattern.MatchString(text) {
			return topic.name
		}
	}
	return ""
}

// ReviewFeedback also separates permission to proceed from praise and marks
// explicit constraint changes for private reflection. Abstain on conflicts.
func ReviewFeedback(previousReply, request string) FeedbackReview {
	q := strings.TrimSpace(request)
	r := strings.TrimSpace(previousReply)
	unrelated := FeedbackReview{Label: "unrelated"}
	uncertain := FeedbackReview{Label: "uncertain"}
	if q == "" || r == "" {
		return uncertain
	}
	if feedbackNoise.MatchString(q) || feedbackNoise.MatchString(r) || feedbackQuote.MatchString(q) {
		return unrelated
	}
	q = strings.TrimRight(strings.ToLower(q), " .!。！")
	if chatPreference.MatchString(q) {
		return unrelated
	}
	if neutralApproval.MatchString(q) {
		unrelated.Approval = true
		return unrelated
	}
	praise := feedbackPraise.MatchString(q)
	exception := feedbackException.MatchString(q)
	constraint := feedbackConstraint.MatchString(q)
	reverse := feedbackReverse.MatchString(q)
	drop, keep := removeRequest.MatchString(q), keepRequest.MatchString(q)
	// A negated requirement reverses the meaning of "required". In praise,
	// the action often appears as a gerund rather than a command.
	if strings.Contains(q, "no longer required") || strings.Contains(q, "not required") || strings.Contains(q, "no longer need") {
		drop, keep = true, false
	}
	if praise {
		drop = drop || strings.Contains(q, "removing") || strings.Contains(q, "dropping")
		keep = keep || strings.Contains(q, "keeping") || strings.Contains(q, "adding")
	}
	if !praise && !reverse && !exception && !constraint && feedbackTask.MatchString(q) {
		return unrelated
	}
	if feedbackAmbiguous.MatchString(q) || (praise && (reverse || exception || constraint)) {
		return uncertain
	}
	if !praise && !reverse && !exception && !constraint && !drop && !keep {
		if feedbackTopic(q) != "" {
			return uncertain
		}
		return unrelated
	}
	r = strings.ToLower(r)
	topic, prior := feedbackTopic(q), feedbackTopic(r)
	if topic != "" && prior != "" && topic != prior && !constraint && !exception {
		return uncertain
	}
	if topic == "" {
		topic = prior
	}
	removed, kept := removedReply.MatchString(r), keptReply.MatchString(r)
	if unsettledReply.MatchString(r) || feedbackQuote.MatchString(r) || chatPreference.MatchString(r) {
		return uncertain
	}
	f := FeedbackReview{Label: "uncertain", Topic: topic}
	switch {
	case exception && (keep || drop || strings.Contains(q, "예외") || strings.Contains(q, "exception")):
		f.Label = "legitimate_exception"
	case constraint && (removed || kept):
		f.Constraint = true
	case praise:
		if removed == kept || (removed && keep) || (kept && (drop || removedReply.MatchString(q) || strings.Contains(q, "제거"))) {
			return uncertain
		}
		f.Label = "positive_confirmation"
		drop, keep = removed, kept
	case reverse && removed != kept:
		f.Label = "confirmed_correction"
	case topic != "" && prior == topic && removed != kept && drop != keep && (drop && kept || keep && removed):
		f.Label = "confirmed_correction"
	default:
		return uncertain
	}
	if drop != keep {
		if drop {
			f.Decision = "remove"
		} else {
			f.Decision = "retain"
		}
	}
	return f
}
