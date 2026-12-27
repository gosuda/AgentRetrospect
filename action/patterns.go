package action

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

const (
	instruction = "instruction"
	correction  = "correction"
	retry       = "retry"
)

func suggestion(p prompt, sample string) string {
	if p.kind == retry {
		return fmt.Sprintf("For attempts like %q, agree on a reproducible pass condition. If it fails again, compare the failures before another attempt.", sample)
	}
	switch p.text {
	case "커밋 푸시":
		return "Agree on a handoff checklist: verify the requested changes and confirm the target branch and authorization before pushing. Past requests are not standing permission."
	case "그렇게 해", "진행", "작업해":
		return "Check the previous reply. Was the developer choosing between options, authorizing a risky change, or simply repeating an existing instruction?"
	case "run tests first", "always run tests first":
		return "Proposed rule for review: run the project tests before starting changes and record any pre-existing failures."
	case "run tests before finishing", "always run tests before finishing":
		return "Proposed rule for review: before handing off a change, report the test command and result, or explain why tests could not run."
	case "run tests", "always run tests":
		return "Consider adding the project test command and the expected passing result to the change checklist."
	}
	if p.kind == correction {
		if m := instead.FindStringSubmatch(p.text); m != nil {
			return fmt.Sprintf("Proposed rule for review: use %s instead of %s. Check the project configuration first and ask if it conflicts.", m[1], m[2])
		}
		return fmt.Sprintf("Review the correction %q. If it applies generally, add a preferred example and a check that would catch the previous behavior.", sample)
	}
	return fmt.Sprintf("Consider a project checklist item for the request %q. Specify when it applies and what result would satisfy it.", sample)
}

type prompt struct{ kind, text string }
type windows uint8

const (
	inCurrent windows = 1 << iota
	inComparison
)

type hit struct {
	*Event
	in windows
}
type group struct {
	prompt
	hits []hit
}
type chain struct {
	last              *Event
	topic             string
	answered, looping bool
	in                windows
}
type detector struct {
	sessions map[session]*chain
	index    map[prompt]*group
	groups   []*group // first appearance, for deterministic ordering on ties
}

func newDetector() detector {
	return detector{sessions: make(map[session]*chain), index: make(map[prompt]*group)}
}

func (d *detector) add(p prompt, e *Event, in windows) {
	g := d.index[p]
	if g == nil {
		g = &group{prompt: p}
		d.index[p] = g
		d.groups = append(d.groups, g)
	}
	g.hits = append(g.hits, hit{e, in})
}

// Only user messages become evidence. Retrying the same task implicitly requires
// a preceding reply, whereas an explicit "try again" is itself a retry signal.
func (d *detector) observe(e *Event, in windows) {
	s := session{e.Source, e.Session}
	c := d.sessions[s]
	if e.Type == Assistant && c != nil && c.last.Turn == e.Turn {
		c.answered = true
	}
	if e.Type != User {
		return
	}
	p := classify(e.Content)
	if p.text == "" {
		delete(d.sessions, s)
		return
	}
	if c == nil {
		c = &chain{}
		d.sessions[s] = c
	}
	if in != 0 && p.kind != retry {
		d.add(p, e, in)
	}
	if p.kind == retry && c.last != nil {
		p.text = c.topic
	}
	// Out-of-window turns provide context for a retry on the boundary, never
	// evidence. An isolated "try again" without a prior attempt is not a loop.
	loop := c.last != nil && (p.kind == retry || (c.answered && c.topic == p.text && c.last.Turn != e.Turn))
	if in != 0 && loop {
		key := prompt{retry, p.text}
		// Count the initial attempt only in windows that also saw the retry.
		if common := c.in & in; !c.looping && common != 0 {
			d.add(key, c.last, common)
		}
		d.add(key, e, in)
	}
	*c = chain{last: e, topic: p.text, looping: loop, in: in}
}

// Match complete request frames. Preserve arguments, negative qualifiers and
// code punctuation; similar keywords alone are not evidence of the same task.
var (
	courtesy        = regexp.MustCompile(`(?i)^(?:please|(?:can|could|would) you|make sure (?:to|you)|제발|부탁인데)[, ]+`)
	correctionStart = regexp.MustCompile(`(?i)^(?:(?:no|nope|wrong|incorrect|actually|correction)[,:.!?—-]+ *|(?:i (?:already )?(?:said|meant|told you to|asked you to)|you forgot to|아니(?:야|요|라니까)?|그게 아니라|말했잖아)[ ,:.!?—-]+)`)
	correctionCue   = regexp.MustCompile(`(?i)\b(?:instead of|rather than|not what i asked|you (?:didn't|did not|missed|ignored)|that's wrong|i already told you)\b|, not |(?:말고|아니라|잘못|틀렸|라고 했|라고 말|잊었|빼먹|하지 말랬)`)
	retryOnly       = regexp.MustCompile(`(?i)^(?:try (?:it |that )?again|retry(?: it)?|(?:run|do) (?:it|that) again|same (?:error|problem|issue)|` +
		`(?:(?:it|that|this|tests?) )?(?:still )?(?:fail(?:s|ed|ing)?|broken|(?:didn't|doesn't|did not|does not) work|not working)|` +
		`(?:다시(?: 한 ?번)?|재시도) *(?:해|시도해|실행해|돌려|해봐|해 봐)? *(?:줘|주세요|봐|봐요|봐 주세요)?|` +
		`(?:여전히|아직도|아직)? *(?:안 ?(?:돼|되네요|됩니다|돼요|됨)|실패(?:해요|했어|했어요)?)|(?:같은|똑같은) (?:오류|에러)(?:야|예요)?)$`)
	acknowledgment = regexp.MustCompile(`(?i)^(?:yes|no|ok(?:ay)?|thanks?(?: you)?|great|hello|hi|sure|네|응|아니요|좋아|감사합니다|고마워|안녕|확인|\[redacted\])$`)
	verb           = regexp.MustCompile(`(?i)^(?:run|use|execute|do|don't|never|always|add|remove|write|test|check|fix|keep|avoid|update|change|stop|only)\b`)
	englishTests   = regexp.MustCompile(`(?i)^(always )?(?:run|execute) (?:the )?(?:tests|test suite)( first| before (?:finishing|you finish|wrapping up|completing the task))?$`)
	koreanTests    = regexp.MustCompile(`^(항상 |매번 )?(먼저 )?테스트(?:를)? *(먼저|부터)? *(?:실행(?:해|하(?:세요|라고))|돌려|돌리(?:세요|라고)|해|하라고)(?: *(?:줘|주세요|라|달라고|달라고 했잖아|했잖아|했잖아요))?$`)
	instead        = regexp.MustCompile(`(?i)^use ([\w.-]+)(?:,? not| instead of| rather than) ([\w.-]+)$`)
	koreanInstead  = regexp.MustCompile(`^([\w.-]+) *(?:말고|대신) +([\w.-]+)(?:을|를)? *(?:써|쓰세요|사용해|사용하세요)(?: *(?:줘|주세요))?$`)
)

// Match entire handoff requests, not restrictions, branch names or extra steps.
var pushRequest = regexp.MustCompile(`(?i)^(?:(?:작업한 ?거|작업 후|수정 후|해결 후) *)?(?:커밋 *(?:후|하고|및)? *)?푸시(?:해 ?(?:줘|주세요))?$|^commit (?:and |& )?push$`)

func classify(text string) prompt {
	s := strings.Join(strings.Fields(text), " ")
	s = strings.TrimRight(s, " !?。！？")
	if !strings.HasSuffix(s, "..") {
		s = strings.TrimSuffix(s, ".")
	}
	kind := instruction
	for {
		if m := courtesy.FindString(s); m != "" {
			s = s[len(m):]
			continue
		}
		if m := correctionStart.FindString(s); m != "" {
			kind, s = correction, s[len(m):]
			continue
		}
		break
	}
	if n := len(s) - len(" please"); n >= 0 && strings.EqualFold(s[n:], " please") {
		s = strings.TrimSuffix(s[:n], ",")
	}
	if acknowledgment.MatchString(s) || !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }) {
		return prompt{}
	}
	if retryOnly.MatchString(s) {
		return prompt{retry, "try again"}
	}
	if correctionCue.MatchString(s) {
		kind = correction
	}
	if pushRequest.MatchString(s) && s != "푸시" {
		return prompt{kind, "커밋 푸시"}
	}
	if m := englishTests.FindStringSubmatch(s); m != nil {
		order := ""
		if strings.EqualFold(m[2], " first") {
			order = " first"
		} else if m[2] != "" {
			order = " before finishing"
		}
		return prompt{kind, strings.ToLower(m[1]) + "run tests" + order}
	}
	if m := koreanTests.FindStringSubmatch(s); m != nil {
		prefix, order := "", ""
		if m[1] != "" {
			prefix = "always "
		}
		if m[2] != "" || m[3] != "" {
			order = " first"
		}
		return prompt{kind, prefix + "run tests" + order}
	}
	if m := instead.FindStringSubmatch(s); m != nil {
		return prompt{correction, "use " + m[1] + " instead of " + m[2]}
	}
	if m := koreanInstead.FindStringSubmatch(s); m != nil {
		return prompt{correction, "use " + m[2] + " instead of " + m[1]}
	}
	if v := verb.FindString(s); v != "" {
		s = strings.ToLower(v) + s[len(v):]
	}
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimSuffix(s, "주세요"), "줘"))
	return prompt{kind, s}
}
