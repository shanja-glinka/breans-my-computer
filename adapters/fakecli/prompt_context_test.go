package fakecli

import (
	"reflect"
	"testing"
)

func TestReadPromptContextKeepsTheUnansweredWindow(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		system, user string
		want         promptContext
	}{
		"a mutual round keeps what was said after the person and the agent itself": {
			system: "You take part in the thread as «Критик». Your role: critic.\n\nThis is mutual round 2 of 2.",
			user: "## Запрос\n[human] Алиса: Стоит ли?\n\n## История\n[agent] Оптимист: Прошлый раунд.\n[human] Алиса: Уточни.\n" +
				"[agent] Критик: Моя реплика.\n[agent] Оптимист: Первая оценка.\n[agent] Скептик: Вторая.\n",
			want: promptContext{agentName: "Критик", round: 2, window: []sliceMessage{
				{authorKind: "agent", author: "Оптимист", text: "Первая оценка."},
				{authorKind: "agent", author: "Скептик", text: "Вторая."},
			}},
		},
		"round 0 has an empty window and may name no agent": {
			system: "This is round 0 of the cycle.",
			user:   "## История\n[agent] Оптимист: Старое.\n[human] Алиса: Новый вопрос.\n",
			want:   promptContext{window: []sliceMessage{}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := readPromptContext(tc.system, tc.user)
			if got.agentName != tc.want.agentName || got.round != tc.want.round || len(got.window) != len(tc.want.window) ||
				(len(got.window) > 0 && !reflect.DeepEqual(got.window, tc.want.window)) {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestNamedByFindsOnlyAnotherAgentsOwnWords(t *testing.T) {
	t.Parallel()
	line := sliceMessage{authorKind: "agent", author: "Оптимист", text: "@Критик, проверь."}
	with := func(change func(*sliceMessage)) []sliceMessage {
		m := line
		change(&m)
		return []sliceMessage{m}
	}
	cases := map[string]struct {
		messages []sliceMessage
		want     string
	}{
		"another agent's @mention": {messages: []sliceMessage{line}, want: "Оптимист"},
		"any case of the name":     {messages: with(func(m *sliceMessage) { m.text = "КРИТИК, ответь" }), want: "Оптимист"},
		"the agent's own message":  {messages: with(func(m *sliceMessage) { m.author = "критик" })},
		"a person's message":       {messages: with(func(m *sliceMessage) { m.authorKind, m.author = "human", "Алиса" })},
		"a longer word":            {messages: with(func(m *sliceMessage) { m.text = "Критики согласны." })},
		"a quoted fragment": {messages: with(func(m *sliceMessage) {
			m.text = "Повторяю «@Критик, проверь» без обращения."
		})},
		"a straight-quoted fragment":    {messages: with(func(m *sliceMessage) { m.text = `Повторяю "Критик, проверь".` })},
		"a name followed by a digit":    {messages: with(func(m *sliceMessage) { m.text = "Критик2 здесь" })},
		"a later whole-word match wins": {messages: with(func(m *sliceMessage) { m.text = "Критики и Критик" }), want: "Оптимист"},
		"no messages":                   {},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := namedBy(tc.messages, "Критик"); got != tc.want {
				t.Fatalf("namedBy = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDemonstrationPositionsCoverEveryEvaluatedStance(t *testing.T) {
	t.Parallel()
	for _, stance := range []string{"supports", "objects", "supports_conditionally", "insufficient_data"} {
		if p, ok := positionOfStance(stance); !ok || p.reply == "" || p.thesis == "" {
			t.Fatalf("no demonstration position for %s", stance)
		}
	}
	if _, ok := positionOfStance(stanceNotEvaluated); ok {
		t.Fatal("not_evaluated never accompanies a public reply")
	}
	first, second := positionOfName("Критик"), positionOfName("Критик")
	if first != second {
		t.Fatal("position of a name is not stable")
	}
}
