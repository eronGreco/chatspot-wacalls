package main

import "encoding/json"

// The shared stream retains all other lines while a migrated line is private.
func withoutSession(raw []byte, excluded string) []byte {
	var event map[string]json.RawMessage
	if json.Unmarshal(raw, &event) != nil {
		return nil
	}
	var session string
	if json.Unmarshal(event["sessionId"], &session) == nil && session == excluded {
		return nil
	}
	var kind string
	_ = json.Unmarshal(event["type"], &kind)
	field := ""
	if kind == "session-list" {
		field = "sessions"
	} else if kind == "call-list" {
		field = "calls"
	}
	if field == "" {
		return raw
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(event[field], &items) != nil {
		return nil
	}
	visible := make([]map[string]json.RawMessage, 0, len(items))
	for _, item := range items {
		key := "sessionId"
		if field == "sessions" {
			key = "id"
		}
		var id string
		if json.Unmarshal(item[key], &id) != nil || id == "" {
			continue
		}
		if id != excluded {
			visible = append(visible, item)
		}
	}
	encoded, _ := json.Marshal(visible)
	event[field] = encoded
	result, _ := json.Marshal(event)
	return result
}
