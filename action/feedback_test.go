package action

import "testing"

func TestClassifyFeedbackRequiresCompatibleContext(t *testing.T) {
	for _, tc := range []struct{ reply, request, want string }{
		{"I added a wrapper.", "Remove that extra layer.", "confirmed_correction"},
		{"I removed the wrapper.", "Remove that extra layer.", "uncertain"},
		{"I added a dependency.", "Remove that extra layer.", "uncertain"},
		{"Should I add a wrapper?", "Remove that extra layer.", "uncertain"},
		{"", "Remove the wrapper again.", "uncertain"},
		{"I didn't remove the wrapper.", "Nice work removing the wrapper!", "uncertain"},
		{"I added a wrapper.", "Nice work removing the wrapper!", "uncertain"},
		{"I removed the wrapper.", "Nice work removing the wrapper!", "positive_confirmation"},
		{"I restored the wrapper.", "Great job, but undo that.", "uncertain"},
		{"I added a wrapper.", "Do we really need this wrapper?", "uncertain"},
		{"wrapper를 추가했어.", "이 wrapper 제거해.", "confirmed_correction"},
		{"wrapper를 제거했어.", "wrapper 제거 잘했어.", "positive_confirmation"},
		{"wrapper를 도입했어.", "이번엔 외부 호환 때문에 필요해.", "legitimate_exception"},
		{"wrapper를 추가했어.", "이 wrapper는 좀 그런데.", "uncertain"},
		{"wrapper를 도입했어.", "기존 wrapper 관련 테스트 확인해.", "unrelated"},
		{"I kept the wrapper.", "We intentionally repeat the call here.", "legitimate_exception"},
		{"테스트를 추가했습니다.", "의도적으로 반복한 거야.", "legitimate_exception"},
		{"I added a wrapper.", "Translate 'Remove that wrapper' into Korean.", "unrelated"},
		{"I added a wrapper.", "> Remove the wrapper\nWhich issue was this from?", "unrelated"},
		{"wrapper를 추가했어.", "문서의 “wrapper 제거해”를 검색해줘.", "unrelated"},
		{"I added a wrapper.", "```text\nRemove that wrapper.\n```", "unrelated"},
		{"I removed the wrapper.", "Please respond in Korean. Great job!", "unrelated"},
		{"래퍼를 제거했어.", "한국어로 짧게 대답해. 잘했어.", "unrelated"},
	} {
		if got := ClassifyFeedback(tc.reply, tc.request); got != tc.want {
			t.Errorf("%q -> %q: got %q, want %q", tc.reply, tc.request, got, tc.want)
		}
	}
}

func TestFeedbackSeparatesPermissionAndChangedRequirements(t *testing.T) {
	for _, q := range []string{"OK", "Sounds good", "LGTM", "Approved", "좋아", "네", "진행해", "좋아요, 진행해줘."} {
		f := ReviewFeedback("I removed the wrapper.", q)
		if f.Label != "unrelated" || !f.Approval || f.Decision != "" {
			t.Errorf("permission %q became a practice: %+v", q, f)
		}
	}
	for _, q := range []string{"Compatibility is no longer required.", "이제 하위 호환성 유지할 필요 없어."} {
		f := ReviewFeedback("I preserved backward compatibility.", q)
		if f.Label != "uncertain" || !f.Constraint || f.Decision != "remove" || f.Topic != "compatibility" {
			t.Errorf("new requirement %q treated as a confirmed mistake: %+v", q, f)
		}
	}
}
