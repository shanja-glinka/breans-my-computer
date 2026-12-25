package webpage

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// found is what act.js says about the element of a step.
type found struct {
	Found    bool    `json:"found"`
	Bad      bool    `json:"bad"` // the selector cannot be read
	Disabled bool    `json:"disabled"`
	Covered  string  `json:"covered"` // what lies over the element
	Wrong    string  `json:"wrong"`   // why the field does not take the value
	Done     bool    `json:"done"`
	Typing   bool    `json:"typing"`
	Holds    bool    `json:"holds"`
	Text     string  `json:"text"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
}

func (l *looker) steps(ctx context.Context, steps []Step) []StepResult {
	out := make([]StepResult, 0, len(steps))
	stopped := false
	for _, s := range steps {
		if stopped {
			out = append(out, StepResult{Note: "не выполнялся: не получился один из шагов перед ним"})
			continue
		}
		l.mu.Lock()
		l.decline = s.Do == "cancel"
		l.dialogs = nil // a question of the page while it loaded is not of this step
		l.mu.Unlock()
		note := l.step(ctx, s)
		l.mu.Lock()
		asked := l.dialogs
		l.dialogs = nil
		l.mu.Unlock()
		answer := "ОК"
		if s.Do == "cancel" {
			answer = "Отмена"
			if note == "" && len(asked) == 0 {
				note = "страница ничего не спросила, отменять было нечего"
			}
		}
		res := StepResult{OK: note == "", Note: note}
		for _, text := range asked {
			res.Note = strings.TrimSpace(res.Note + " Страница показала окно «" + text + "», нажато «" + answer + "».")
		}
		out = append(out, res)
		stopped = !res.OK && s.Do != "expect"
	}
	return out
}

// step does one step and returns what went wrong, or "".
func (l *looker) step(ctx context.Context, s Step) string {
	if (s.Do == "click" || s.Do == "cancel" || s.Do == "fill" || s.Do == "expect") && strings.Trim(s.Target, "! ") == "" {
		return "не сказано, какой элемент нужен"
	}
	switch s.Do {
	case "reload":
		if l.b.Call(ctx, l.b.PageSession(), "Page.reload", nil, nil) != nil {
			return "страница не перезагрузилась"
		}
		return l.arrived(ctx)
	case "click", "cancel":
		f, why := l.seek(ctx, "click", s.Target, "")
		if why == "" {
			l.mu.Lock()
			l.dialogs = nil // what the page asked while the element was looked for is no answer to this press
			l.mu.Unlock()
			why = l.press(ctx, f)
		}
		return why
	case "fill":
		f, why := l.seek(ctx, "fill", s.Target, s.Value)
		switch {
		case why != "" || f.Done:
			return why
		case !f.Typing:
			return l.press(ctx, f) // a check box
		case s.Value == "":
			return l.key(ctx, "Delete")
		}
		if l.b.Call(ctx, l.b.PageSession(), "Input.insertText", map[string]any{"text": s.Value}, nil) != nil {
			return "текст не вводится"
		}
		return ""
	case "press":
		if s.Target != "" {
			if _, why := l.seek(ctx, "focus", s.Target, ""); why != "" {
				return why
			}
		}
		return l.key(ctx, s.Value)
	case "wait":
		if s.Target == "" {
			ms, err := strconv.Atoi(strings.TrimSpace(s.Value))
			if err != nil || ms < 0 || ms > 15000 {
				return "пауза — число миллисекунд до 15000"
			}
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(ms) * time.Millisecond):
			}
			return ""
		}
		_, why := l.seek(ctx, "find", s.Target, "")
		return why
	case "expect":
		return l.expect(ctx, s.Target, s.Value)
	}
	return "нет такого действия: есть click, cancel, fill, press, wait, reload и expect"
}

func (l *looker) act(ctx context.Context, op, target, value string) (found, error) {
	args, _ := json.Marshal([]string{op, target, value})
	var f found
	err := l.b.Eval(ctx, l.b.PageSession(), "("+strings.TrimSpace(actScript)+")(..."+string(args)+")", &f)
	return f, err
}

// until repeats try for up to [StepTimeout] while it returns why the step cannot be done yet.
func until(ctx context.Context, try func() (why string, final bool)) string {
	end := time.Now().Add(StepTimeout)
	for {
		why, final := try()
		if why == "" || final || time.Now().After(end) || ctx.Err() != nil {
			return why
		}
		select {
		case <-ctx.Done():
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (l *looker) seek(ctx context.Context, op, target, value string) (f found, why string) {
	why = until(ctx, func() (string, bool) {
		var err error
		if f, err = l.act(ctx, op, target, value); err != nil {
			return "страница не отвечает", false
		}
		switch {
		case f.Bad:
			return "селектор не читается: " + target, true
		case !f.Found:
			return "на странице не видно «" + target + "»", false
		case f.Disabled:
			return "«" + target + "» нельзя нажать: элемент выключен", false
		case f.Covered != "":
			return "«" + target + "» закрыт другим элементом: " + cleanText(f.Covered, 100), false
		}
		return cleanText(f.Wrong, 300), false
	})
	return f, why
}

func (l *looker) press(ctx context.Context, f found) string {
	for _, kind := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
		mouse := map[string]any{"type": kind, "x": f.X, "y": f.Y, "button": "left", "clickCount": 1}
		if kind == "mouseMoved" {
			mouse = map[string]any{"type": kind, "x": f.X, "y": f.Y}
		}
		if err := l.b.Call(ctx, l.b.PageSession(), "Input.dispatchMouseEvent", mouse, nil); err != nil {
			return "нажатие не прошло"
		}
	}
	return l.arrived(ctx)
}

var errDead = errors.New("webpage: the page of a step did not open")

// arrived lets the page answer to a click or a key and reports a step that led to a page that did not open.
func (l *looker) arrived(ctx context.Context) string {
	l.rest(ctx, stepRest)
	var at string
	if l.b.Eval(ctx, l.b.PageSession(), "location.href", &at) == nil && dead(at) {
		return l.notOpened(ctx, errDead).Error()
	}
	return ""
}

func (l *looker) key(ctx context.Context, name string) string {
	codes := map[string]int{
		"Enter": 13, "Escape": 27, "Tab": 9, "Backspace": 8, "Delete": 46, "Space": 32, "ArrowLeft": 37, "ArrowUp": 38, "ArrowRight": 39,
		"ArrowDown": 40, "Home": 36, "End": 35, "PageUp": 33, "PageDown": 34,
	}
	text, key := map[string]string{"Enter": "\r", "Space": " "}[name], name
	code, known := codes[name]
	switch {
	case name == "Space":
		key = " "
	case !known && utf8.RuneCountInString(name) == 1:
		text = name
	case !known:
		return "нет такой клавиши: есть Enter, Escape, Tab, Backspace, Delete, Space, стрелки (ArrowDown), Home, End, PageUp, PageDown и один знак"
	}
	for _, kind := range []string{"keyDown", "keyUp"} {
		event := map[string]any{"type": kind, "key": key, "windowsVirtualKeyCode": code}
		if known {
			event["code"] = name
		}
		if kind == "keyDown" && text != "" {
			event["text"] = text
		}
		if err := l.b.Call(ctx, l.b.PageSession(), "Input.dispatchKeyEvent", event, nil); err != nil {
			return "клавиша не нажалась"
		}
	}
	return l.arrived(ctx)
}

func (l *looker) expect(ctx context.Context, target, value string) string {
	plain, absent := strings.CutPrefix(target, "!")
	return until(ctx, func() (string, bool) {
		f, err := l.act(ctx, "find", plain, value)
		there := f.Found && (value == "" || f.Holds)
		switch {
		case err != nil:
			return "страница не отвечает", false
		case f.Bad:
			return "селектор не читается: " + plain, true
		case absent && there && value == "":
			return "«" + plain + "» всё ещё видно", false
		case absent && there:
			return "в «" + plain + "» всё ещё есть «" + value + "»", false
		case absent || there:
			return "", true
		case !f.Found:
			return "на странице не видно «" + plain + "»", false
		}
		return "в «" + plain + "» нет «" + value + "», там: " + cleanText(f.Text, 120), false
	})
}
