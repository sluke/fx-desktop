package chrome

import (
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"fx-desktop/internal/conversation"
)

func questionCard(host func() ConversationHost, p Palette, r *ChatPermission) {
	choices := make([]*ui.Signal[string], len(r.Questions))
	custom := make([]*ui.Signal[string], len(r.Questions))
	for i := range r.Questions {
		choices[i] = ui.NewSignal("")
		custom[i] = ui.NewSignal("")
	}
	// answerFor reads one question's current answer with its mode: the exact
	// selected choice, or the typed supplement when the question is free
	// text or the user picked the Custom ("Other") radio. A selected choice
	// counts even when its value is all whitespace; typed text must not be
	// blank. ok reports whether an answer exists yet.
	answerFor := func(i int, q conversation.Question) (conversation.FormAnswer, bool) {
		v := choices[i].Get()
		if len(q.Choices) == 0 {
			if strings.TrimSpace(custom[i].Get()) == "" {
				return conversation.FormAnswer{}, false
			}
			return conversation.FormAnswer{Text: custom[i].Get()}, true
		}
		if q.Custom != "" && v == q.Custom {
			if strings.TrimSpace(custom[i].Get()) == "" {
				return conversation.FormAnswer{}, false
			}
			return conversation.FormAnswer{Text: custom[i].Get(), Custom: true}, true
		}
		if v == "" {
			return conversation.FormAnswer{}, false
		}
		return conversation.FormAnswer{Text: v}, true
	}
	isComplete := func() bool {
		for i, q := range r.Questions {
			if _, ok := answerFor(i, q); !ok {
				return false
			}
			for j := 0; j < i; j++ {
				if r.Questions[j].Key == q.Key {
					return false
				}
			}
		}
		return true
	}
	collect := func() map[string]conversation.FormAnswer {
		answers := make(map[string]conversation.FormAnswer, len(choices))
		for i, q := range r.Questions {
			answer, ok := answerFor(i, q)
			if !ok {
				return nil
			}
			if _, dup := answers[q.Key]; dup {
				return nil
			}
			answers[q.Key] = answer
		}
		return answers
	}
	disabled := func() bool {
		h := host()
		return h.Stopping || h.AnswerForm == nil || h.Permission == nil || h.Permission.ID != r.ID
	}
	ui.Column().Style(style.Width(style.Fill), style.Gap(Space3), style.Background(p.Surface), style.Padding(Space4, Space6), style.Radius(RadiusControl)).Children(func() {
		ui.ScrollView().Style(style.Width(style.Fill), style.MaxHeight(162)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(Space3)).Children(func() {

				for i, q := range r.Questions {
					ui.Text(q.Title).Style(style.FontSize(TypeInput), style.TextColor(p.InkStrong)).Selectable()
					for _, v := range q.Choices {
						ui.Radio(choices[i], v, v).Style(style.FontSize(TypeControl))
						if desc := optionDescription(r.Title, q.Title, v); desc != "" {
							ui.Text(desc).Style(style.FontSize(TypeControl), style.TextColor(p.InkMuted), style.Padding(Space0, Space10)).Selectable()
						}
					}
					ui.Show(func() bool { return len(q.Choices) == 0 || (q.Custom != "" && choices[i].Get() == q.Custom) }, func() {
						ui.TextArea(custom[i]).Lines(1, 3).Label("Answer "+q.Title).Style(style.Width(style.Fill), style.FontSize(TypeInput))
					})
				}
			})
		})
		ui.Row().Style(style.Gap(Space3)).Children(func() {
			ui.Button("Submit answers").Style(style.FontSize(TypeControl)).Disabled(func() bool { return disabled() || !isComplete() }).OnClick(func() {
				if a := collect(); a != nil && !disabled() {
					host().AnswerForm(r.ID, a)
				}
			})
			ui.Button("Decline").Style(style.FontSize(TypeControl)).Disabled(disabled).OnClick(func() {
				if !disabled() {
					host().AnswerForm(r.ID, nil)
				}
			})
		})
	})
}

// fx includes the option explanations in the message, not in oneOf.
func optionDescription(message, title, option string) string {
	_, body, ok := strings.Cut(message, title+"\n")
	if !ok {
		return ""
	}
	body, _, _ = strings.Cut(body, "\n\n")
	prefix := "- " + option + ": "
	for rem := body; rem != ""; {
		line, next, found := strings.Cut(rem, "\n")
		if desc, ok := strings.CutPrefix(line, prefix); ok {
			return desc
		}
		if !found {
			break
		}
		rem = next
	}
	return ""
}
