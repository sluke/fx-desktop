package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"fx-desktop/internal/acp"
	"fx-desktop/internal/conversation"
)

func clientCapabilities() map[string]any {
	return map[string]any{
		"session":     map[string]any{"notices": struct{}{}},
		"auth":        map[string]bool{"terminal": true},
		"elicitation": map[string]any{"form": struct{}{}},
	}
}

// Accept the string-choice schema issued by ask_user_question. Do not
// silently submit a partial response to a different MCP schema: a schema
// this client cannot express exactly (an unknown constraint, a required key
// that is duplicated or does not match the properties) is refused here and
// answered with the existing cancel branch, never downgraded to free text.
func parseQuestions(p acp.Packet) (string, *conversation.Permission) {
	var data struct {
		SessionID, Mode, Message string
		RequestedSchema          json.RawMessage
	}
	if json.Unmarshal(p.Params, &data) != nil || data.Mode != "form" || data.SessionID == "" || len(p.ID) == 0 {
		return "", nil
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(data.RequestedSchema, &top) != nil {
		return "", nil
	}
	for key := range top {
		switch key {
		case "type", "title", "description", "$schema", "required", "properties", "additionalProperties":
		default:
			return "", nil
		}
	}
	var schema struct {
		Type       string
		Required   []string
		Properties map[string]json.RawMessage
	}
	if json.Unmarshal(data.RequestedSchema, &schema) != nil || schema.Type != "object" || len(schema.Required) < 1 || len(schema.Required) > 20 || len(schema.Required) != len(schema.Properties) {
		return "", nil
	}
	r := &conversation.Permission{ID: string(p.ID), Title: data.Message}
	seen := make(map[string]bool, len(schema.Required))
	for _, key := range schema.Required {
		raw, ok := schema.Properties[key]
		if key == "" || seen[key] || !ok {
			return "", nil
		}
		seen[key] = true
		var rawField map[string]json.RawMessage
		if json.Unmarshal(raw, &rawField) != nil {
			return "", nil
		}
		for name := range rawField {
			switch name {
			case "type", "title", "description", "oneOf", "enum":
			default:
				return "", nil
			}
		}
		var field struct {
			Type, Title, Description string
			Enum                     []string
		}
		if json.Unmarshal(raw, &field) != nil || field.Type != "string" {
			return "", nil
		}
		_, hasEnum := rawField["enum"]
		_, hasOneOf := rawField["oneOf"]
		if hasEnum && hasOneOf {
			return "", nil
		}
		q := conversation.Question{Key: key, Title: field.Title}
		var choices []string
		switch {
		case hasEnum:
			// An enum is a choice list, not free text: it becomes the
			// question's choices and formResult re-checks against them.
			if len(field.Enum) < 1 || len(field.Enum) > 7 {
				return "", nil
			}
			choices = field.Enum
		case hasOneOf:
			// oneOf is a choice constraint whenever the key is present:
			// empty, null, or options with unsupported nested constraints
			// are refused instead of downgraded to free text.
			parsed, ok := parseOneOfChoices(rawField["oneOf"])
			if !ok {
				return "", nil
			}
			choices = parsed
		default:
			// Free-text input is allowed only when no choice constraint
			// (enum or oneOf) appears on the property.
		}
		choiceSeen := make(map[string]bool, len(choices))
		for _, choice := range choices {
			if choice == "" || choiceSeen[choice] {
				return "", nil
			}
			choiceSeen[choice] = true
			q.Choices = append(q.Choices, choice)
		}
		if len(q.Choices) > 0 && q.Choices[len(q.Choices)-1] == "Other" {
			q.Custom = "Other"
		}
		r.Questions = append(r.Questions, q)
	}
	if len(seen) != len(schema.Properties) {
		return "", nil
	}
	return data.SessionID, r
}

func parseOneOfChoices(raw json.RawMessage) ([]string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil, false
	}
	var rawOpts []json.RawMessage
	if json.Unmarshal(trimmed, &rawOpts) != nil || len(rawOpts) < 1 || len(rawOpts) > 7 {
		return nil, false
	}
	choices := make([]string, 0, len(rawOpts))
	for _, rawOpt := range rawOpts {
		choice, ok := parseOneOfChoice(rawOpt)
		if !ok {
			return nil, false
		}
		choices = append(choices, choice)
	}
	return choices, true
}

func parseOneOfChoice(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	var opt map[string]json.RawMessage
	if json.Unmarshal(trimmed, &opt) != nil || opt == nil {
		return "", false
	}
	for name, val := range opt {
		switch name {
		case "const":
		case "title", "description":
			if _, ok := unmarshalJSONString(val); !ok {
				return "", false
			}
		case "type":
			if typ, ok := unmarshalJSONString(val); !ok || typ != "string" {
				return "", false
			}
		default:
			return "", false
		}
	}
	rawConst, ok := opt["const"]
	if !ok {
		return "", false
	}
	choice, ok := unmarshalJSONString(rawConst)
	if !ok || choice == "" {
		return "", false
	}
	return choice, true
}

func unmarshalJSONString(raw json.RawMessage) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(trimmed, &s) != nil {
		return "", false
	}
	return s, true
}

func (c *chatSession) requestForm(p acp.Packet) {
	sid, r := parseQuestions(p)
	c.mu.Lock()
	client := c.client
	ok := r != nil && !c.closed && !c.stopping && (sid == c.sessionID || c.sessionID == "") && c.enqueuePermissionLocked(r)
	c.mu.Unlock()
	if ok {
		c.invalidate()
	} else if client != nil && len(p.ID) > 0 {
		go client.Respond(p.ID, map[string]string{"action": "cancel"})
	}
}

func (c *chatSession) popPermissionLocked() {
	c.permission = nil
	if len(c.permissionQueue) > 0 {
		c.permission = c.permissionQueue[0]
		c.permissionQueue[0] = nil
		c.permissionQueue = c.permissionQueue[1:]
	}
}

// formResult validates plain string answers. It stays for callers that
// have no mode information (tests, direct answers): an exact choice match
// wins, a non-choice text on a Custom question is the supplement.
func formResult(questions []conversation.Question, answers map[string]string) (map[string]any, string, bool) {
	if answers == nil {
		return map[string]any{"action": "decline"}, "", true
	}
	modeled := make(map[string]conversation.FormAnswer, len(answers))
	for key, text := range answers {
		modeled[key] = conversation.FormAnswer{Text: text}
	}
	return formResultMode(questions, modeled)
}

// formResultMode validates answers while preserving each value exactly as
// selected or typed. Blankness is a separate check from the submitted
// value: an all-whitespace *choice* is a real option and submits verbatim,
// while blank free text (or a blank Other supplement) is no answer at all.
// A Custom-mode answer always goes out as the Custom choice plus the
// supplement message, even when the supplement equals another choice —
// the mode the user picked is intent, never inferred back from the text.
func formResultMode(questions []conversation.Question, answers map[string]conversation.FormAnswer) (map[string]any, string, bool) {
	if answers == nil {
		return map[string]any{"action": "decline"}, "", true
	}
	content := make(map[string]string, len(questions))
	seen := make(map[string]bool, len(questions))
	var custom []string
	for i, q := range questions {
		if q.Key == "" || seen[q.Key] {
			return nil, "", false
		}
		seen[q.Key] = true
		answer, answered := answers[q.Key]
		if !answered {
			return nil, "", false
		}
		a := answer.Text
		switch {
		case answer.Custom:
			if q.Custom == "" || len(q.Choices) == 0 || strings.TrimSpace(a) == "" {
				return nil, "", false
			}
			custom = append(custom, fmt.Sprintf("Answer %d (%s): %s", i+1, q.Title, a))
			content[q.Key] = q.Custom
		case len(q.Choices) > 0 && slices.Contains(q.Choices, a):
			// Exact match on the offered value, whitespace and all.
			content[q.Key] = a
		case strings.TrimSpace(a) == "":
			return nil, "", false
		case len(q.Choices) > 0:
			// No exact choice and no declared Other mode: only a Custom
			// question may accept this as a supplement.
			if q.Custom == "" {
				return nil, "", false
			}
			custom = append(custom, fmt.Sprintf("Answer %d (%s): %s", i+1, q.Title, a))
			content[q.Key] = q.Custom
		default:
			content[q.Key] = a
		}
	}
	if len(answers) != len(seen) {
		// An answer for a key the form never asked would silently widen
		// the response beyond the schema.
		return nil, "", false
	}
	extra := strings.Join(custom, "\n")
	return map[string]any{"action": "accept", "content": content}, extra, len(extra) <= 64<<10
}

func (c *chatSession) answerForm(id string, answers map[string]conversation.FormAnswer) {
	c.mu.Lock()
	p := c.permission
	if c.closed || c.stopping || p == nil || p.ID != id || len(p.Questions) == 0 || c.client == nil {
		c.mu.Unlock()
		return
	}
	response, extra, ok := formResultMode(p.Questions, answers)
	if !ok || (extra != "" && !c.steering) {
		c.problem = "Choose an option for each question or shorten the custom answers."
		c.mu.Unlock()
		c.invalidate()
		return
	}
	client, sid, gen := c.client, c.sessionID, c.turnGen
	c.popPermissionLocked()
	c.mu.Unlock()
	c.invalidate()
	go func() {
		if extra == "" {
			if err := client.Respond(json.RawMessage(id), response); err != nil {
				c.fail(err)
			}
			return
		}
		// fx 0.0.21 rejects arbitrary values in oneOf. Send the selected
		// Other and the user's exact clarification in the same running turn.
		params := map[string]any{"sessionId": sid, "prompt": promptBlocks(extra, nil, nil), "_meta": map[string]any{"fx": map[string]bool{"steer": true}}}
		if err := client.CallThenRespond(c.ctx, "session/prompt", params, json.RawMessage(id), response); err != nil {
			c.mu.Lock()
			if !c.closed && c.turnGen == gen && !c.stopping {
				c.problem = err.Error()
			}
			c.mu.Unlock()
			c.invalidate()
		}
	}()
}
