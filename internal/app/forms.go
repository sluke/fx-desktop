package app

import (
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
// silently submit a partial response to a different MCP schema.
func parseQuestions(p acp.Packet) (string, *conversation.Permission) {
	var data struct {
		SessionID, Mode, Message string
		RequestedSchema          struct {
			Type       string
			Required   []string
			Properties map[string]struct {
				Type, Title string
				OneOf       []struct{ Const string }
			}
		}
	}
	if json.Unmarshal(p.Params, &data) != nil || data.Mode != "form" || data.SessionID == "" || len(p.ID) == 0 {
		return "", nil
	}
	schema := data.RequestedSchema
	if schema.Type != "object" || len(schema.Required) < 1 || len(schema.Required) > 20 || len(schema.Required) != len(schema.Properties) {
		return "", nil
	}
	r := &conversation.Permission{ID: string(p.ID), Title: data.Message}
	for _, key := range schema.Required {
		field := schema.Properties[key]
		if key == "" || field.Type != "string" || len(field.OneOf) > 7 {
			return "", nil
		}
		q := conversation.Question{Key: key, Title: field.Title}
		for _, opt := range field.OneOf {
			if opt.Const == "" {
				return "", nil
			}
			q.Choices = append(q.Choices, opt.Const)
		}
		if len(q.Choices) > 0 && q.Choices[len(q.Choices)-1] == "Other" {
			q.Custom = "Other"
		}
		r.Questions = append(r.Questions, q)
	}
	return data.SessionID, r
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

func formResult(questions []conversation.Question, answers map[string]string) (map[string]any, string, bool) {
	if answers == nil {
		return map[string]any{"action": "decline"}, "", true
	}
	content := make(map[string]string, len(questions))
	var custom []string
	for i, q := range questions {
		a := strings.TrimSpace(answers[q.Key])
		if a == "" {
			return nil, "", false
		}
		if len(q.Choices) > 0 && !slices.Contains(q.Choices, a) {
			if q.Custom == "" {
				return nil, "", false
			}
			custom = append(custom, fmt.Sprintf("Answer %d (%s): %s", i+1, q.Title, a))
			a = q.Custom
		}
		content[q.Key] = a
	}
	extra := strings.Join(custom, "\n")
	return map[string]any{"action": "accept", "content": content}, extra, len(extra) <= 64<<10
}

func (c *chatSession) answerForm(id string, answers map[string]string) {
	c.mu.Lock()
	p := c.permission
	if c.closed || c.stopping || p == nil || p.ID != id || len(p.Questions) == 0 || c.client == nil {
		c.mu.Unlock()
		return
	}
	response, extra, ok := formResult(p.Questions, answers)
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
