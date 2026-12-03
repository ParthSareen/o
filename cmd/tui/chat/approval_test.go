package chat

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	coreagent "github.com/ParthSareen/o/agent"
	"github.com/ParthSareen/o/api"
)

func testApprovalRequest() coreagent.ApprovalRequest {
	return coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{{
			ToolCallID:    "call-1",
			ToolName:      "edit",
			Args:          map[string]any{"path": "note.txt"},
			ApprovalScope: "edit",
		}},
	}
}

func testApprovalState(allowAll bool, scopes map[string]bool) *coreagent.ApprovalState {
	state := &coreagent.ApprovalState{}
	state.Set(allowAll, scopes)
	return state
}

func TestChatApprovalApprovesOnce(t *testing.T) {
	reply := make(chan coreagent.Approval, 1)
	m := chatModel{
		approvalPrompt: &chatApprovalPrompt{
			request: testApprovalRequest(),
			reply:   reply,
		},
		events: make(chan tea.Msg),
	}

	updated, cmd := m.updateApprovalPrompt(tea.KeyMsg{Type: tea.KeyEnter})
	if cmd == nil {
		t.Fatal("approval should resume waiting for agent events")
	}
	fm := updated.(chatModel)
	if fm.approvalPrompt != nil {
		t.Fatal("approval prompt should close")
	}
	result := <-reply
	if !result.Allow || result.AllowAll {
		t.Fatalf("approval = %#v, want allow once", result)
	}
}

func TestChatApprovalAllowsTool(t *testing.T) {
	reply := make(chan coreagent.Approval, 1)
	m := chatModel{
		approvalPrompt: &chatApprovalPrompt{
			request: testApprovalRequest(),
			reply:   reply,
			cursor:  1,
		},
		events: make(chan tea.Msg),
	}

	updated, _ := m.updateApprovalPrompt(tea.KeyMsg{Type: tea.KeyEnter})
	fm := updated.(chatModel)
	if fm.allowAllToolsEnabled() {
		t.Fatal("allowing a tool should not enable full access")
	}
	if !fm.approvalState.Allows("edit") {
		t.Fatal("edit scope was not saved")
	}
	result := <-reply
	if !result.Allow || result.AllowAll || len(result.AllowScopes) != 1 || result.AllowScopes[0] != "edit" {
		t.Fatalf("approval = %#v, want per-tool approval", result)
	}
}

func TestChatApprovalDenyContinuesRun(t *testing.T) {
	reply := make(chan coreagent.Approval, 1)
	m := chatModel{
		approvalPrompt: &chatApprovalPrompt{
			request: testApprovalRequest(),
			reply:   reply,
			cursor:  2,
		},
		events: make(chan tea.Msg),
	}

	updated, _ := m.updateApprovalPrompt(tea.KeyMsg{Type: tea.KeyEnter})
	fm := updated.(chatModel)
	if fm.status == "denied" {
		t.Fatal("deny should leave the run live, not mark it denied")
	}
	result := <-reply
	if result.Allow || !result.Continue {
		t.Fatalf("approval = %#v, want a continuing deny", result)
	}
	if result.Reason == "" {
		t.Fatal("deny should carry a reason for the model-facing tool result")
	}
}

func TestChatApprovalLabelsSecondChoiceAsPerTool(t *testing.T) {
	lines := stripANSI(strings.Join(renderApprovalChoices(testApprovalRequest(), 1, 80), "\n"))
	if !strings.Contains(lines, "2. Always allow Edit") {
		t.Fatalf("approval choices = %q, want per-tool option", lines)
	}
	if strings.Contains(lines, "Approve all") {
		t.Fatalf("approval choices = %q, should not offer approve all as option 2", lines)
	}
}

func TestChatApprovalLabelsShellChoiceAsCommandScoped(t *testing.T) {
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{{
			ToolCallID:    "call-1",
			ToolName:      "bash",
			Args:          map[string]any{"command": "pwd"},
			ApprovalScope: "bash\x00pwd",
		}},
	}
	lines := stripANSI(strings.Join(renderApprovalChoices(request, 1, 80), "\n"))
	if !strings.Contains(lines, "2. Always allow this command") {
		t.Fatalf("approval choices = %q, want command-scoped option", lines)
	}
	if strings.Contains(lines, "Always allow Bash") {
		t.Fatalf("approval choices = %q, should not offer top-level Bash approval", lines)
	}
}

func TestChatApprovalUsesShellNameForPermissionPrompt(t *testing.T) {
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{{
			ToolCallID:    "call-1",
			ToolName:      "bash",
			Args:          map[string]any{"command": "pwd"},
			ApprovalScope: "bash\x00pwd",
		}},
	}

	detail := stripANSI(approvalRequestDetail(request, 80))
	if !strings.Contains(detail, "$ pwd") {
		t.Fatalf("approval detail should show command prompt, got %q", detail)
	}

	m := chatModel{}
	m.upsertApprovalToolEntries(request)
	if len(m.entries) != 1 {
		t.Fatalf("entries = %#v", m.entries)
	}
	line := stripANSI(toolStatusLine(m.entries[0]))
	if !strings.Contains(line, `Bash("pwd")`) || !strings.Contains(line, "needs approval") {
		t.Fatalf("approval status line = %q", line)
	}
}

func TestChatApprovalRendersSkillLoad(t *testing.T) {
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{{
			ToolCallID:    "call-skill-1",
			ToolName:      "skill",
			Args:          map[string]any{"name": "release-notes"},
			ApprovalScope: "skill",
		}},
	}

	lines := stripANSI(strings.Join((&chatModel{approvalPrompt: &chatApprovalPrompt{request: request}}).renderApprovalPromptLines(80), "\n"))
	for _, want := range []string{"name: release-notes", "2. Always allow skill"} {
		if !strings.Contains(lines, want) {
			t.Fatalf("skill approval prompt missing %q:\n%s", want, lines)
		}
	}

	m := chatModel{}
	m.upsertApprovalToolEntries(request)
	if len(m.entries) != 1 || !strings.Contains(stripANSI(toolStatusLine(m.entries[0])), `skill("release-notes") needs approval`) {
		t.Fatalf("skill approval entry = %#v", m.entries)
	}
}

func TestChatApprovalPromptShowsDeniedReview(t *testing.T) {
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{{
			ToolCallID: "call-1",
			ToolName:   "bash",
			Args:       map[string]any{"command": "git push --force"},
		}},
		DeniedReview: &coreagent.ReviewDecision{
			Outcome:   "deny",
			Risk:      "high",
			Rationale: "force pushing rewrites shared history",
		},
	}
	m := chatModel{
		approvalPrompt: &chatApprovalPrompt{request: request},
	}

	lines := stripANSI(strings.Join(m.renderApprovalPromptLines(80), "\n"))
	for _, want := range []string{"auto review denied (high risk)", "force pushing rewrites shared history", "1. Approve once"} {
		if !strings.Contains(lines, want) {
			t.Fatalf("escalated approval prompt missing %q:\n%s", want, lines)
		}
	}
}

func TestChatApprovalPromptOmitsDuplicateBatchDetails(t *testing.T) {
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{
			{
				ToolCallID:    "call-1",
				ToolName:      "bash",
				Args:          map[string]any{"command": "git rev-parse --abbrev-ref HEAD"},
				ApprovalScope: "bash\x00git rev-parse --abbrev-ref HEAD",
			},
			{
				ToolCallID:    "call-2",
				ToolName:      "bash",
				Args:          map[string]any{"command": "git branch -a"},
				ApprovalScope: "bash\x00git branch -a",
			},
		},
	}
	m := chatModel{
		approvalPrompt: &chatApprovalPrompt{request: request},
	}

	lines := stripANSI(strings.Join(m.renderApprovalPromptLines(120), "\n"))
	if strings.Contains(lines, `Bash("git rev-parse --abbrev-ref HEAD")`) || strings.Contains(lines, `Bash("git branch -a")`) {
		t.Fatalf("batched approval prompt should not duplicate visible tool rows:\n%s", lines)
	}
	for _, want := range []string{"1. Approve once", "2. Always allow these requests", "3. Deny"} {
		if !strings.Contains(lines, want) {
			t.Fatalf("batched approval prompt missing %q:\n%s", want, lines)
		}
	}
}

func TestChatApprovalKeepsQueuedBatchCallsVisible(t *testing.T) {
	reply := make(chan coreagent.Approval, 1)
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{
			{
				ToolCallID:    "call-1",
				ToolName:      "bash",
				Args:          map[string]any{"command": "git rev-parse --abbrev-ref HEAD"},
				ApprovalScope: "bash\x00git rev-parse --abbrev-ref HEAD",
			},
			{
				ToolCallID:    "call-2",
				ToolName:      "bash",
				Args:          map[string]any{"command": "git branch -a"},
				ApprovalScope: "bash\x00git branch -a",
			},
		},
	}
	m := chatModel{
		running: true,
		events:  make(chan tea.Msg),
	}
	m.openApprovalPrompt(chatApprovalPromptMsg{request: request, reply: reply})

	updated, _ := m.resolveApprovalPrompt(chatApprovalChoice{allow: true})
	m = updated.(chatModel)
	m.applyAgentEvent(coreagent.Event{
		Type:       coreagent.EventToolStarted,
		ToolCallID: "call-1",
		ToolName:   "bash",
		Args:       request.Calls[0].Args,
	})
	m.applyAgentEvent(coreagent.Event{
		Type:       coreagent.EventToolFinished,
		ToolCallID: "call-1",
		ToolName:   "bash",
		Args:       request.Calls[0].Args,
		Content:    "parth-agent-tui\n",
	})
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "I'm on branch parth-agent-tui."})

	transcript := stripANSI(m.renderTranscript(180))
	for _, want := range []string{
		`Bash("git rev-parse --abbrev-ref HEAD")`,
		`Bash("git branch -a")`,
		"I'm on branch parth-agent-tui.",
	} {
		if !strings.Contains(transcript, want) {
			t.Fatalf("transcript missing %q:\n%s", want, transcript)
		}
	}
}

func TestChatApprovalPromptRepaintsFlowTranscript(t *testing.T) {
	reply := make(chan coreagent.Approval, 1)
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{
			{
				ToolCallID:    "call-1",
				ToolName:      "web_fetch",
				Args:          map[string]any{"url": "https://parthsareen.com/"},
				ApprovalScope: "web_fetch",
			},
			{
				ToolCallID:    "call-2",
				ToolName:      "web_fetch",
				Args:          map[string]any{"url": "https://github.com/ParthSareen"},
				ApprovalScope: "web_fetch",
			},
		},
	}
	m := chatModel{
		running:          true,
		width:            160,
		flowPrintedLines: 1,
		entries: []chatEntry{
			{role: "user", content: "research parth"},
		},
	}

	updated, cmd := m.Update(chatApprovalPromptMsg{request: request, reply: reply})
	if cmd == nil {
		t.Fatal("opening approval should repaint flow transcript")
	}
	fm := updated.(chatModel)
	transcript := stripANSI(fm.renderTranscript(160))
	for _, want := range []string{
		`Web Fetch("https://parthsareen.com/") needs approval`,
		`Web Fetch("https://github.com/ParthSareen") needs approval`,
	} {
		if !strings.Contains(transcript, want) {
			t.Fatalf("transcript missing %q:\n%s", want, transcript)
		}
	}
}

func TestChatApprovalResolutionRepaintsFlowTranscript(t *testing.T) {
	reply := make(chan coreagent.Approval, 1)
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{
			{
				ToolCallID:    "call-1",
				ToolName:      "web_fetch",
				Args:          map[string]any{"url": "https://parthsareen.com/"},
				ApprovalScope: "web_fetch",
			},
			{
				ToolCallID:    "call-2",
				ToolName:      "web_fetch",
				Args:          map[string]any{"url": "https://github.com/ParthSareen"},
				ApprovalScope: "web_fetch",
			},
		},
	}
	m := chatModel{
		running: true,
		width:   160,
		events:  make(chan tea.Msg),
		entries: []chatEntry{
			{role: "user", content: "research parth"},
		},
	}
	m.openApprovalPrompt(chatApprovalPromptMsg{request: request, reply: reply})
	printed := len(m.transcriptLines(160))
	m.flowPrintedLines = printed

	updated, cmd := m.resolveApprovalPrompt(chatApprovalChoice{allow: true})
	if cmd == nil {
		t.Fatal("approval resolution should keep waiting for agent events")
	}
	fm := updated.(chatModel)
	if fm.flowPrintedLines >= printed {
		t.Fatalf("approval resolution should repaint and hold queued rows, flowPrintedLines = %d, was %d", fm.flowPrintedLines, printed)
	}
	if result := <-reply; !result.Allow {
		t.Fatalf("approval = %#v, want allow", result)
	}
}

func TestChatApprovalBatchCollapsesAtNextToolBoundary(t *testing.T) {
	reply := make(chan coreagent.Approval, 1)
	request := coreagent.ApprovalRequest{
		WorkingDir: "/repo",
		Calls: []coreagent.ApprovalToolCall{
			{
				ToolCallID:    "call-1",
				ToolName:      "bash",
				Args:          map[string]any{"command": "git rev-parse --abbrev-ref HEAD"},
				ApprovalScope: "bash\x00git rev-parse --abbrev-ref HEAD",
			},
			{
				ToolCallID:    "call-2",
				ToolName:      "bash",
				Args:          map[string]any{"command": "git branch -a"},
				ApprovalScope: "bash\x00git branch -a",
			},
		},
	}
	m := chatModel{
		running: true,
		events:  make(chan tea.Msg),
	}
	m.openApprovalPrompt(chatApprovalPromptMsg{request: request, reply: reply})

	updated, _ := m.resolveApprovalPrompt(chatApprovalChoice{allow: true})
	m = updated.(chatModel)
	for _, call := range request.Calls {
		m.applyAgentEvent(coreagent.Event{
			Type:       coreagent.EventToolStarted,
			ToolCallID: call.ToolCallID,
			ToolName:   call.ToolName,
			Args:       call.Args,
		})
		m.applyAgentEvent(coreagent.Event{
			Type:       coreagent.EventToolFinished,
			ToolCallID: call.ToolCallID,
			ToolName:   call.ToolName,
			Args:       call.Args,
			Content:    "ok\n",
		})
	}
	m.applyAgentEvent(coreagent.Event{Type: coreagent.EventMessageDelta, Content: "I'm on branch parth-agent-tui."})

	transcript := stripANSI(m.renderTranscript(180))
	if strings.Contains(transcript, "Ran 2 commands") {
		t.Fatalf("completed batch should stay expanded until the next tool boundary:\n%s", transcript)
	}
	if !strings.Contains(transcript, `Bash("git branch -a")`) {
		t.Fatalf("completed batch should keep concrete command rows before the next boundary:\n%s", transcript)
	}

	m.applyAgentEvent(coreagent.Event{
		Type:       coreagent.EventToolStarted,
		ToolCallID: "call-3",
		ToolName:   "bash",
		Args:       map[string]any{"command": "git status --short"},
	})
	transcript = stripANSI(m.renderTranscript(180))
	if !strings.Contains(transcript, "Ran 2 commands") {
		t.Fatalf("completed batch should collapse when a new tool starts:\n%s", transcript)
	}
	if !strings.Contains(transcript, `Bash("git status --short")`) {
		t.Fatalf("new running command should remain concrete after previous batch collapses:\n%s", transcript)
	}
}

func TestChatApprovalPrompterCancels(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result, err := (chatApprovalPrompter{ch: make(chan tea.Msg)}).PromptApproval(ctx, testApprovalRequest())
	if err != nil {
		t.Fatal(err)
	}
	if result.Allow || result.Reason == "" {
		t.Fatalf("approval = %#v, want canceled denial", result)
	}
}

func TestChatApprovalControllerAutoApprovesAfterFullAccessToggle(t *testing.T) {
	events := make(chan tea.Msg, 1)
	state := testApprovalState(false, nil)
	controller := newChatApprovalController(events, state)
	state.GrantAll()

	result, err := controller.PromptApproval(context.Background(), testApprovalRequest())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Allow || !result.AllowAll {
		t.Fatalf("approval = %#v, want full-access approval", result)
	}
	select {
	case msg := <-events:
		t.Fatalf("approval UI event should not be sent after full access toggle: %#v", msg)
	default:
	}
}

func TestChatPermissionToggleSyncsRunningApprovalController(t *testing.T) {
	events := make(chan tea.Msg, 1)
	state := testApprovalState(false, nil)
	m := chatModel{
		approvalState:      state,
		approvalController: newChatApprovalController(events, state),
	}

	updated, _ := m.togglePermissionMode()
	fm := updated.(chatModel)
	result, err := fm.approvalController.PromptApproval(context.Background(), testApprovalRequest())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Allow || !result.AllowAll {
		t.Fatalf("approval = %#v, want full-access approval", result)
	}
}

func TestChatPermissionToggleFromFullAccessRequiresReviewInRunningController(t *testing.T) {
	events := make(chan tea.Msg, 1)
	state := testApprovalState(true, nil)
	m := chatModel{
		approvalState:      state,
		approvalController: newChatApprovalController(events, state),
	}

	updated, _ := m.togglePermissionMode()
	fm := updated.(chatModel)
	if fm.allowAllToolsEnabled() {
		t.Fatal("full access should be disabled")
	}

	resultCh := make(chan coreagent.Approval, 1)
	go func() {
		result, err := fm.approvalController.PromptApproval(context.Background(), testApprovalRequest())
		if err != nil {
			resultCh <- coreagent.Approval{Reason: err.Error()}
			return
		}
		resultCh <- result
	}()

	select {
	case msg := <-events:
		prompt, ok := msg.(chatApprovalPromptMsg)
		if !ok {
			t.Fatalf("event = %#v, want approval prompt", msg)
		}
		prompt.reply <- coreagent.Approval{Reason: "denied"}
	case <-time.After(time.Second):
		t.Fatal("expected approval prompt after toggling from full access to review")
	}

	result := <-resultCh
	if result.Allow {
		t.Fatalf("approval = %#v, want review prompt result", result)
	}
}

func TestChatApprovalPromptSkippedWhenFullAccessEnabledInFlight(t *testing.T) {
	reply := make(chan coreagent.Approval, 1)
	// Full access is on by the time the buffered approval request reaches the
	// UI (toggled after the agent sent the request but before Update ran).
	// The stale prompt must not surface; the request is auto-approved.
	m := chatModel{approvalState: testApprovalState(true, nil), running: true}

	updated, _ := m.Update(chatApprovalPromptMsg{request: testApprovalRequest(), reply: reply})
	fm := updated.(chatModel)

	if fm.approvalPrompt != nil {
		t.Fatalf("approval prompt = %#v, want nil (full access on)", fm.approvalPrompt)
	}
	if got := fm.status; got == "approval required" {
		t.Fatalf("status = %q, should not show approval required", got)
	}
	select {
	case result := <-reply:
		if !result.Allow || !result.AllowAll {
			t.Fatalf("approval = %#v, want full-access approval", result)
		}
	default:
		t.Fatal("expected auto-approval sent on the reply channel")
	}
}

type fakeReviewChatClient struct {
	responses [][]api.ChatResponse
	requests  []*api.ChatRequest
}

func (c *fakeReviewChatClient) Chat(ctx context.Context, req *api.ChatRequest, fn api.ChatResponseFunc) error {
	c.requests = append(c.requests, req)
	if len(c.responses) == 0 {
		return errors.New("review model unavailable")
	}
	responses := c.responses[0]
	c.responses = c.responses[1:]
	for _, response := range responses {
		if err := fn(response); err != nil {
			return err
		}
	}
	return nil
}

func reviewDecisionChunks(outcome, risk, rationale string) []api.ChatResponse {
	args := api.NewToolCallFunctionArguments()
	args.Set("risk_level", risk)
	args.Set("user_authorization", "high")
	args.Set("outcome", outcome)
	args.Set("rationale", rationale)
	return []api.ChatResponse{{
		Message: api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{
			ID:       "review_1",
			Function: api.ToolCallFunction{Name: "submit_decision", Arguments: args},
		}}},
		Done: true,
	}}
}

func TestDefaultPermissionMode(t *testing.T) {
	tests := []struct {
		allowAll, autoReview bool
		want                 coreagent.ApprovalMode
	}{
		{false, false, coreagent.ApprovalModeReview},
		{false, true, coreagent.ApprovalModeAuto},
		{true, false, coreagent.ApprovalModeFull},
		{true, true, coreagent.ApprovalModeFull},
	}
	for _, tt := range tests {
		if got := defaultPermissionMode(tt.allowAll, tt.autoReview); got != tt.want {
			t.Errorf("defaultPermissionMode(%v, %v) = %v, want %v", tt.allowAll, tt.autoReview, got, tt.want)
		}
	}
}

func TestChatPermissionToggleCyclesThroughAuto(t *testing.T) {
	events := make(chan tea.Msg, 1)
	state := testApprovalState(false, nil)
	m := chatModel{
		opts:               Options{Client: &fakeReviewChatClient{}, Model: "test-model"},
		approvalState:      state,
		approvalController: newChatApprovalController(events, state),
		defaultAllowAll:    false,
		defaultAutoReview:  false,
	}

	updated, _ := m.togglePermissionMode()
	fm := updated.(chatModel)
	if fm.permissionMode() != coreagent.ApprovalModeAuto || fm.status != "auto mode enabled" {
		t.Fatalf("first toggle = %v %q, want auto mode", fm.permissionMode(), fm.status)
	}
	if !fm.opts.AutoReview || fm.opts.AllowAllTools {
		t.Fatalf("opts out of sync with auto mode: auto=%v full=%v", fm.opts.AutoReview, fm.opts.AllowAllTools)
	}

	updated, _ = fm.togglePermissionMode()
	fm = updated.(chatModel)
	if fm.permissionMode() != coreagent.ApprovalModeFull || fm.status != "full access enabled" {
		t.Fatalf("second toggle = %v %q, want full access", fm.permissionMode(), fm.status)
	}

	updated, _ = fm.togglePermissionMode()
	fm = updated.(chatModel)
	if fm.permissionMode() != coreagent.ApprovalModeReview || fm.status != "review mode enabled" {
		t.Fatalf("third toggle = %v %q, want review mode", fm.permissionMode(), fm.status)
	}
}

func TestChatPermissionToggleWithoutAutoSkipsAuto(t *testing.T) {
	events := make(chan tea.Msg, 1)
	state := testApprovalState(false, nil)
	// No client: auto mode is unavailable, so the cycle is review <-> full.
	m := chatModel{
		approvalState:      state,
		approvalController: newChatApprovalController(events, state),
	}

	updated, _ := m.togglePermissionMode()
	fm := updated.(chatModel)
	if fm.permissionMode() != coreagent.ApprovalModeFull {
		t.Fatalf("toggle = %v, want full access without auto", fm.permissionMode())
	}
}

func TestChatAutoReviewSessionPrompterGrades(t *testing.T) {
	// Allow: the reviewer grades directly and no human prompt appears.
	client := &fakeReviewChatClient{responses: [][]api.ChatResponse{
		reviewDecisionChunks("allow", "low", "grades fine"),
	}}
	events := make(chan tea.Msg, 1)
	state := testApprovalState(false, nil)
	state.SetMode(coreagent.ApprovalModeAuto)
	m := chatModel{
		opts:               Options{Client: client, Model: "test-model"},
		approvalState:      state,
		approvalController: newChatApprovalController(events, state),
	}

	result, err := m.autoReviewSessionPrompter().PromptApproval(context.Background(), testApprovalRequest())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Allow {
		t.Fatal("reviewer allow should allow")
	}
	select {
	case msg := <-events:
		t.Fatalf("grading should not surface a human prompt: %#v", msg)
	default:
	}
	if len(client.requests) != 1 {
		t.Fatalf("expected one grading call, got %d", len(client.requests))
	}
}

func TestChatAutoReviewSessionPrompterEscalatesDeny(t *testing.T) {
	// Deny: non-critical reviewer denies escalate to the human prompt, whose
	// answer is final; the review verdict stays attached to the result.
	client := &fakeReviewChatClient{responses: [][]api.ChatResponse{
		reviewDecisionChunks("deny", "medium", "grades fine"),
	}}
	events := make(chan tea.Msg, 1)
	state := testApprovalState(false, nil)
	state.SetMode(coreagent.ApprovalModeAuto)
	m := chatModel{
		opts:               Options{Client: client, Model: "test-model"},
		approvalState:      state,
		approvalController: newChatApprovalController(events, state),
	}

	resultCh := make(chan coreagent.Approval, 1)
	go func() {
		result, err := m.autoReviewSessionPrompter().PromptApproval(context.Background(), testApprovalRequest())
		if err != nil {
			resultCh <- coreagent.Approval{Reason: err.Error()}
			return
		}
		resultCh <- result
	}()

	select {
	case msg := <-events:
		prompt, ok := msg.(chatApprovalPromptMsg)
		if !ok {
			t.Fatalf("event = %#v, want approval prompt", msg)
		}
		prompt.reply <- coreagent.Approval{Allow: false, Reason: "human agrees"}
	case <-time.After(time.Second):
		t.Fatal("reviewer deny should surface the human prompt")
	}

	select {
	case result := <-resultCh:
		if result.Allow {
			t.Fatal("human deny should block")
		}
		if result.Review == nil || result.Review.Outcome != "deny" {
			t.Fatalf("result should carry the review verdict, got %+v", result.Review)
		}
	case <-time.After(time.Second):
		t.Fatal("escalated approval did not return")
	}
}

func TestChatAutoReviewSessionPrompterFallsBackToHuman(t *testing.T) {
	// No scripted response: the grading call fails and the wrapper must fall
	// back to the human prompt.
	client := &fakeReviewChatClient{}
	events := make(chan tea.Msg, 1)
	state := testApprovalState(false, nil)
	state.SetMode(coreagent.ApprovalModeAuto)
	m := chatModel{
		opts:               Options{Client: client, Model: "test-model"},
		approvalState:      state,
		approvalController: newChatApprovalController(events, state),
	}

	resultCh := make(chan coreagent.Approval, 1)
	go func() {
		result, err := m.autoReviewSessionPrompter().PromptApproval(context.Background(), testApprovalRequest())
		if err != nil {
			resultCh <- coreagent.Approval{Reason: err.Error()}
			return
		}
		resultCh <- result
	}()

	select {
	case msg := <-events:
		prompt, ok := msg.(chatApprovalPromptMsg)
		if !ok {
			t.Fatalf("event = %#v, want approval prompt", msg)
		}
		prompt.reply <- coreagent.Approval{Allow: true}
	case <-time.After(time.Second):
		t.Fatal("grading failure should fall back to the human prompt")
	}

	result := <-resultCh
	if !result.Allow {
		t.Fatalf("approval = %#v, want the human approval", result)
	}
}

func TestChatAutoReviewerFollowsModelSwitch(t *testing.T) {
	state := testApprovalState(false, nil)
	m := chatModel{
		opts:          Options{Client: &fakeReviewChatClient{}, Model: "model-a"},
		approvalState: state,
	}
	if got := m.ensureAutoReviewer().Model; got != "model-a" {
		t.Fatalf("reviewer model = %q, want model-a", got)
	}

	if err := m.applyModelSelection("model-b", false); err != nil {
		t.Fatal(err)
	}
	if got := m.ensureAutoReviewer().Model; got != "model-b" {
		t.Fatalf("reviewer model = %q after switching models, want model-b", got)
	}
}

func TestChatAutoReviewerKeepsConfiguredReviewModel(t *testing.T) {
	m := chatModel{
		opts: Options{Client: &fakeReviewChatClient{}, Model: "model-a", ReviewModel: "reviewer-x"},
	}
	if got := m.ensureAutoReviewer().Model; got != "reviewer-x" {
		t.Fatalf("reviewer model = %q, want reviewer-x", got)
	}

	if err := m.applyModelSelection("model-b", false); err != nil {
		t.Fatal(err)
	}
	if got := m.ensureAutoReviewer().Model; got != "reviewer-x" {
		t.Fatalf("reviewer model = %q after switching models, want configured reviewer-x", got)
	}
}

func TestChatReviewCommand(t *testing.T) {
	t.Run("opens picker", func(t *testing.T) {
		m := chatModel{
			ctx:   context.Background(),
			width: 100,
			opts: Options{
				Model:       "session-model",
				ReviewModel: "reviewer-x",
				ModelOptions: func(context.Context) ([]ModelOption, error) {
					return []ModelOption{
						{Name: "session-model", Description: "local"},
						{Name: "reviewer-x", Description: "local"},
					}, nil
				},
			},
		}
		updated, cmd := m.handleReviewerCommand("")
		if cmd != nil {
			t.Fatal("/reviewer should not return a command")
		}
		m = updated.(chatModel)
		if m.modelPicker == nil || !m.modelPickerReview {
			t.Fatal("review model picker was not opened")
		}
		if m.opts.ReviewModel != "reviewer-x" {
			t.Fatalf("review model = %q, want unchanged", m.opts.ReviewModel)
		}
		view := stripANSI(m.View())
		if !strings.Contains(view, "Select review model") || !strings.Contains(view, reviewModelFollowItem) || !strings.Contains(view, "reviewer-x") {
			t.Fatalf("review model picker view missing content: %q", view)
		}
	})

	t.Run("picker selection sets the review model", func(t *testing.T) {
		m := chatModel{
			ctx:   context.Background(),
			width: 100,
			opts: Options{
				Client: &fakeReviewChatClient{},
				Model:  "session-model",
				ModelOptions: func(context.Context) ([]ModelOption, error) {
					return []ModelOption{
						{Name: "session-model", Description: "local"},
						{Name: "reviewer-x", Description: "local"},
					}, nil
				},
			},
		}
		updated, _ := m.handleReviewerCommand("")
		m = updated.(chatModel)
		m.modelPicker.UpdateNavigation(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("reviewer")})
		updated, _ = m.selectModel()
		m = updated.(chatModel)
		if m.opts.Model != "session-model" {
			t.Fatalf("session model = %q, want unchanged", m.opts.Model)
		}
		if m.opts.ReviewModel != "reviewer-x" {
			t.Fatalf("review model = %q, want reviewer-x", m.opts.ReviewModel)
		}
		if got := m.ensureAutoReviewer().Model; got != "reviewer-x" {
			t.Fatalf("reviewer model = %q, want reviewer-x", got)
		}
		if m.modelPicker != nil {
			t.Fatal("picker should be closed after selection")
		}
	})

	t.Run("picker follow row restores the session model", func(t *testing.T) {
		m := chatModel{
			ctx:   context.Background(),
			width: 100,
			opts: Options{
				Client:      &fakeReviewChatClient{},
				Model:       "session-model",
				ReviewModel: "reviewer-x",
				ModelOptions: func(context.Context) ([]ModelOption, error) {
					return []ModelOption{
						{Name: "session-model", Description: "local"},
						{Name: "reviewer-x", Description: "local"},
					}, nil
				},
			},
		}
		updated, _ := m.handleReviewerCommand("model")
		m = updated.(chatModel)
		m.modelPicker.UpdateNavigation(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("selected")})
		updated, _ = m.selectModel()
		m = updated.(chatModel)
		if m.opts.ReviewModel != "selected" {
			t.Fatalf("review model = %q, want selected", m.opts.ReviewModel)
		}
		if got := m.ensureAutoReviewer().Model; got != "session-model" {
			t.Fatalf("reviewer model = %q, want the session model", got)
		}
	})

	t.Run("set", func(t *testing.T) {
		m := chatModel{opts: Options{Client: &fakeReviewChatClient{}, Model: "session-model"}}
		m.handleReviewerCommand("model reviewer-x")
		if m.opts.ReviewModel != "reviewer-x" {
			t.Fatalf("review model = %q, want reviewer-x", m.opts.ReviewModel)
		}
		if got := m.ensureAutoReviewer().Model; got != "reviewer-x" {
			t.Fatalf("reviewer model = %q, want reviewer-x", got)
		}
		last := m.entries[len(m.entries)-1]
		if !strings.Contains(last.content, "Auto review model: reviewer-x") {
			t.Fatalf("entry = %#v, want the new review model", last)
		}
	})

	t.Run("set selected", func(t *testing.T) {
		m := chatModel{opts: Options{Client: &fakeReviewChatClient{}, Model: "session-model", ReviewModel: "old-reviewer"}}
		m.handleReviewerCommand("model selected")
		if m.opts.ReviewModel != "selected" {
			t.Fatalf("review model = %q, want selected", m.opts.ReviewModel)
		}
		if got := m.ensureAutoReviewer().Model; got != "session-model" {
			t.Fatalf("reviewer model = %q, want the session model", got)
		}
	})

	t.Run("set bare name and bare selected", func(t *testing.T) {
		m := chatModel{opts: Options{Client: &fakeReviewChatClient{}, Model: "session-model"}}
		m.handleReviewerCommand("reviewer-x")
		if m.opts.ReviewModel != "reviewer-x" {
			t.Fatalf("review model = %q, want reviewer-x", m.opts.ReviewModel)
		}
		m.handleReviewerCommand("selected")
		if m.opts.ReviewModel != "selected" {
			t.Fatalf("review model = %q, want selected", m.opts.ReviewModel)
		}
	})

	t.Run("usage error", func(t *testing.T) {
		m := chatModel{opts: Options{Model: "session-model"}}
		m.handleReviewerCommand("model one two")
		if m.status != "error" {
			t.Fatalf("status = %q, want error", m.status)
		}
		last := m.entries[len(m.entries)-1]
		if last.role != "error" || !strings.Contains(last.content, "usage: /reviewer") {
			t.Fatalf("entry = %#v, want usage help", last)
		}
		if m.opts.ReviewModel != "" {
			t.Fatalf("review model = %q, want unchanged", m.opts.ReviewModel)
		}
	})
}
