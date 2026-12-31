package main

import (
	"encoding/json"
	"fmt"
	"testing"
)

func TestLockCleanupMessage(t *testing.T) {
	err := fmt.Errorf("delete denied: %q", "lock\nname")
	want := fmt.Sprintf("error while unlocking: %v", err)
	if got := lockCleanupMessage(false, err); got != want {
		t.Fatalf("unexpected text message: %q", got)
	}

	var message struct {
		MessageType string `json:"message_type"`
		During      string `json:"during"`
		Message     string `json:"message"`
	}
	if decodeErr := json.Unmarshal([]byte(lockCleanupMessage(true, err)), &message); decodeErr != nil {
		t.Fatal(decodeErr)
	}
	if message.MessageType != "warning" || message.During != "unlock" || message.Message != want {
		t.Fatalf("unexpected JSON warning: %+v", message)
	}
}
