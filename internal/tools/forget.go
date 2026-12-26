// SPDX-License-Identifier: AGPL-3.0-or-later

package tools

import (
	"context"
	"errors"
	"fmt"

	"github.com/TaraTheStar/fintan/internal/bank"
	"github.com/TaraTheStar/fintan/internal/person"
)

// Forgetting is how a conversation asks for one of its persona's memories to
// be removed. It files the ask; only its person's passkey removes anything.
type Forgetting interface {
	AskForget(conversation string, record int64) (bank.Record, error)
}

// ForgetTool asks a persona's person to have it forget something. It cannot
// do it: a page the persona read could talk it out of what its person told
// it to keep. It carries a number and no words of the model's, so what is
// approved is the memory itself.
type ForgetTool struct{}

func (ForgetTool) Name() string { return "forget" }
func (ForgetTool) Description() string {
	return "Ask your person to remove one of your memories that is wrong or out of date. Give its number, as `recall` shows it. " +
		"This only asks: they are shown the memory in this conversation and remove it with their passkey, or keep it. " +
		"To correct a memory, `remember` it as it should be and then ask to forget the old one."
}
func (ForgetTool) Parameters() map[string]any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"memory": map[string]any{"type": "integer", "description": "The number of the memory, such as 12 for #12"},
		},
		"required": []string{"memory"},
	}
}

func (ForgetTool) Run(_ context.Context, args map[string]any, tc *Context) (Result, error) {
	if tc == nil || tc.Forgetting == nil {
		return Result{LLMOutput: "Nothing can be forgotten from here; nothing was asked."}, nil
	}
	n, ok := args["memory"].(float64)
	if !ok || n < 1 || n != float64(int64(n)) {
		return Result{}, errors.New("memory must be the number of one of your memories, as `recall` shows it")
	}
	rec, err := tc.Forgetting.AskForget(tc.Conversation, int64(n))
	var refused *person.Refusal
	if errors.As(err, &refused) {
		return Result{LLMOutput: "Not asked: " + refused.Error() + "."}, nil
	}
	if err != nil {
		return Result{}, fmt.Errorf("ask to forget: %w", err)
	}
	return Result{LLMOutput: fmt.Sprintf("Asked your person to have you forget #%d, %q. You still hold it until they approve, in this conversation, with their passkey.", rec.ID, rec.Title)}, nil
}
