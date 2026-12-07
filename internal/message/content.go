package message

import (
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/stringext"
)

type MessageRole string

const (
	Assistant MessageRole = "assistant"
	User      MessageRole = "user"
	System    MessageRole = "system"
	Tool      MessageRole = "tool"
)

// mediaLoadFailedPlaceholder is the text substituted for image data that
// cannot be decoded during session replay.
const mediaLoadFailedPlaceholder = "[Image data could not be loaded]"

// QueuedPromptSeparator joins prompts that were queued behind a running
// turn into the single user message created when the queue drains. The
// transcript's queued placeholder joins with the same separator so it
// materializes into that message.
const QueuedPromptSeparator = "\n\n"

type FinishReason string

const (
	FinishReasonEndTurn   FinishReason = "end_turn"
	FinishReasonMaxTokens FinishReason = "max_tokens"
	FinishReasonToolUse   FinishReason = "tool_use"
	FinishReasonCanceled  FinishReason = "canceled"
	FinishReasonError     FinishReason = "error"
	// FinishReasonContentFilter is a provider safety/refusal stop
	// (Anthropic stop_reason=refusal, OpenAI content_filter, etc.).
	// The TUI renders this as a REFUSED banner rather than a silent
	// empty turn.
	FinishReasonContentFilter FinishReason = "content_filter"
	// FinishReasonInterrupted closes a turn whose process stopped before
	// the turn finished: it was found unfinished when harness next opened
	// the database.
	FinishReasonInterrupted FinishReason = "interrupted"

	// Should never happen
	FinishReasonUnknown FinishReason = "unknown"
)

// ContentPart is one piece of a message. partType names its stored
// encoding, so a part type cannot exist without one.
//
//sumtype:decl
type ContentPart interface {
	partType() partType
}

type ReasoningContent struct {
	Thinking         string                             `json:"thinking"`
	Signature        string                             `json:"signature"`
	ThoughtSignature string                             `json:"thought_signature"` // Used for google
	ToolID           string                             `json:"tool_id"`           // Used for openrouter google models
	ResponsesData    *openai.ResponsesReasoningMetadata `json:"responses_data"`
	StartedAt        int64                              `json:"started_at,omitempty"`
	FinishedAt       int64                              `json:"finished_at,omitempty"`
}

func (tc ReasoningContent) String() string {
	return tc.Thinking
}
func (ReasoningContent) partType() partType { return reasoningType }

type TextContent struct {
	Text string `json:"text"`
}

func (tc TextContent) String() string {
	return tc.Text
}

func (TextContent) partType() partType { return textType }

type ImageURLContent struct {
	URL    string `json:"url"`
	Detail string `json:"detail,omitempty"`
}

func (iuc ImageURLContent) String() string {
	return iuc.URL
}

func (ImageURLContent) partType() partType { return imageURLType }

type BinaryContent struct {
	Path     string
	MIMEType string
	Data     []byte
}

func (bc BinaryContent) String(p catalog.InferenceProvider) string {
	base64Encoded := base64.StdEncoding.EncodeToString(bc.Data)
	if p == catalog.InferenceProviderOpenAI {
		return "data:" + bc.MIMEType + ";base64," + base64Encoded
	}
	return base64Encoded
}

func (BinaryContent) partType() partType { return binaryType }

type ToolCall struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Input            string `json:"input"`
	ProviderExecuted bool   `json:"provider_executed"`
	Finished         bool   `json:"finished"`
	// MCPServer names the MCP server the called tool belongs to, empty
	// for built-in and extension tools. The wire name cannot say it
	// unambiguously: a server name may hold the underscore that joins
	// it to the tool's.
	MCPServer string `json:"mcp_server,omitempty"`
}

func (ToolCall) partType() partType { return toolCallType }

type ToolResult struct {
	ToolCallID string `json:"tool_call_id"`
	Name       string `json:"name"`
	Content    string `json:"content"`
	Data       string `json:"data"`
	MIMEType   string `json:"mime_type"`
	Metadata   string `json:"metadata"`
	IsError    bool   `json:"is_error"`
	// Canceled marks an error result that is a deliberate stop (the user
	// cancelled the call, or the tool halted the turn) rather than a
	// failure, so it can be shown as a warning instead of an error.
	Canceled bool `json:"canceled,omitempty"`
}

func (ToolResult) partType() partType { return toolResultType }

type Finish struct {
	Reason  FinishReason `json:"reason"`
	Time    int64        `json:"time"`
	Message string       `json:"message,omitempty"`
	Details string       `json:"details,omitempty"`
}

func (Finish) partType() partType { return finishType }

// ShellCommand stores a bang-mode shell command and its output as a
// distinct content part so it can be reconstructed on session restore.
type ShellCommand struct {
	Command  string `json:"command"`
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
}

func (ShellCommand) partType() partType { return shellCommandType }

// SubagentNote is a message a running background sub-agent pushed to its
// orchestrator through the send_message tool. It is stored as a user
// message so the orchestrator's next step reads it, but it is
// LLM-to-LLM communication rather than conversation the user wrote or
// saw: renderers skip it, and the background tasks strip is where the
// report-back surfaces.
type SubagentNote struct {
	AgentName      string `json:"agent_name"`
	Handle         string `json:"handle,omitempty"`
	ChildSessionID string `json:"child_session_id,omitempty"`
	Text           string `json:"text"`
}

func (sn SubagentNote) String() string {
	return fmt.Sprintf("[Message from background agent %q (handle %s)]\n%s", sn.AgentName, sn.Handle, sn.Text)
}

func (SubagentNote) partType() partType { return subagentNoteType }

// ContextNote is context the harness put in front of the model on its
// own: a directory's instructions, an auto-activated skill, a
// language-server report, the execution-state snapshot, the runtime
// environment, or the prompt of a turn harness started on its own to
// keep the agent working. Nobody typed it and nobody reads it in the transcript,
// so renderers skip it like a SubagentNote. It is stored as a user
// message all the same, because a note that only lives in one step's
// request sits past every cached token and is paid for again on every
// step; a stored row has a fixed place in the history the model is sent
// and is cached like the rest of it.
type ContextNote struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// The kinds of ContextNote the agent writes.
const (
	ContextNoteRuntime               = "runtime"
	ContextNoteExecutionState        = "execution_state"
	ContextNoteDirectoryInstructions = "directory_instructions"
	ContextNoteSkill                 = "skill"
	ContextNoteDiagnostics           = "diagnostics"
	ContextNotePeers                 = "peers"
	ContextNoteNextSteps             = "next_steps"
	ContextNoteGoal                  = "goal"
	ContextNoteResume                = "resume"
	ContextNoteVerification          = "verification"
)

func (ContextNote) partType() partType { return contextNoteType }

// ContextNotes returns all ContextNote parts from the message.
func (m *Message) ContextNotes() []ContextNote {
	return PartsOf[ContextNote](m)
}

// ContextNotesOnly reports whether the message carries nothing but
// harness context notes (and the Finish part persistence appends to
// every non-assistant message). Such a message is history for the
// model, not conversation for the reader.
func (m *Message) ContextNotesOnly() bool {
	notes := 0
	for _, part := range m.Parts {
		switch part.(type) {
		case ContextNote:
			notes++
		case Finish:
		default:
			return false
		}
	}
	return notes > 0
}

// ShellCommands returns all ShellCommand parts from the message.
func (m *Message) ShellCommands() []ShellCommand { return PartsOf[ShellCommand](m) }

// SubagentNotes returns all SubagentNote parts from the message.
func (m *Message) SubagentNotes() []SubagentNote { return PartsOf[SubagentNote](m) }

// PartOf returns the first part of m with type T, if any. Single source
// for the part-type scans the UI re-typed per call site.
func PartOf[T ContentPart](m *Message) (T, bool) {
	var zero T
	if m == nil {
		return zero, false
	}
	for _, part := range m.Parts {
		if t, ok := part.(T); ok {
			return t, true
		}
	}
	return zero, false
}

// HasPart reports whether m carries at least one part with type T.
func HasPart[T ContentPart](m *Message) bool {
	_, ok := PartOf[T](m)
	return ok
}

// PartsOf returns every part of m with type T: an empty, non-nil slice
// when there are none (nil only for a nil message).
func PartsOf[T ContentPart](m *Message) []T {
	if m == nil {
		return nil
	}
	out := []T{}
	for _, part := range m.Parts {
		if t, ok := part.(T); ok {
			out = append(out, t)
		}
	}
	return out
}

// SubagentNotesOnly reports whether the message carries nothing but
// sub-agent report-backs. Persistence appends a Finish bookkeeping part
// to every non-assistant message, so a report-back persists as
// [SubagentNote, Finish]; comparing SubagentNotes to Parts directly
// would miss that and render an empty user bubble. Finish parts carry
// no user-visible content and are ignored here.
func (m *Message) SubagentNotesOnly() bool {
	notes := 0
	for _, part := range m.Parts {
		switch part.(type) {
		case SubagentNote:
			notes++
		case Finish:
		default:
			return false
		}
	}
	return notes > 0
}

// CountsInTranscript reports whether m is conversation the reader sees,
// and so counts toward its session's message_count. Summaries and rows
// whose every part is model-only bookkeeping (context notes, sub-agent
// report-backs, the finish marker) do not. A row with no parts yet, an
// assistant message before it streams, does. The store writes this with
// every create and update; the count triggers only read it.
func (m *Message) CountsInTranscript() bool {
	if m.IsSummaryMessage {
		return false
	}
	if len(m.Parts) == 0 {
		return true
	}
	for _, part := range m.Parts {
		switch part.(type) {
		case ContextNote, SubagentNote, Finish:
		default:
			return true
		}
	}
	return false
}

type Message struct {
	ID               string
	Role             MessageRole
	SessionID        string
	Parts            []ContentPart
	Model            string
	Provider         catalog.InferenceProvider
	CreatedAt        int64
	UpdatedAt        int64
	IsSummaryMessage bool
	// PrismModelID and PrismModelName identify the model that actually
	// served the turn, as reported by the Hyper Prism model router
	// headers. Empty when the turn was not routed through Prism.
	PrismModelID   string
	PrismModelName string
	// PrismHypercreditSavings and PrismDollarSavings are the savings
	// from routing through Prism, as reported by its savings trailers.
	// Nil when not reported. When both are present the hypercredit
	// figure is the one shown.
	PrismHypercreditSavings *float64
	PrismDollarSavings      *float64

	// Builders backing the two parts that grow one provider delta at a
	// time. Concatenating a string per delta copies everything received
	// so far on every token, which is quadratic in the length of the
	// response; a builder appends with amortized growth and hands back
	// the accumulated string without copying it.
	//
	// They are an optimization, never the source of truth: the parts
	// stay authoritative and a builder that has fallen out of step with
	// its part (a retry, a clone, a message read back from the database)
	// is rebuilt from it. See [Message.appendTo].
	textBuilder      *strings.Builder
	reasoningBuilder *strings.Builder
	// toolInputBuilder does the same for the input of the tool call
	// streaming now, the one toolInputID names. Calls stream one after
	// another; a provider that interleaves them only costs a rebuild
	// when the stream switches calls.
	toolInputBuilder *strings.Builder
	toolInputID      string
}

// appendTo appends delta to current using builder, returning the grown
// string. The builder is rebuilt from current whenever the two have
// drifted apart, which is what makes every other path free to replace or
// drop a part without knowing a builder exists.
func appendTo(builder **strings.Builder, current, delta string) string {
	if *builder == nil || (*builder).Len() != len(current) {
		*builder = &strings.Builder{}
		(*builder).Grow(len(current) + len(delta))
		(*builder).WriteString(current)
	}
	(*builder).WriteString(delta)
	// strings.Builder never rewrites bytes it has already handed out, so
	// String is a view of the buffer rather than a copy of it.
	return (*builder).String()
}

// textPart returns the first text part of m as a mutable pointer and its
// index. A text part held as an interface value is upgraded to a pointer
// in place, so a streaming message pays for the boxing once and every
// delta after it mutates the same part rather than re-boxing a fresh
// struct into the interface. A message with no text part yields nil, -1.
func (m *Message) textPart() (*TextContent, int) {
	for i, part := range m.Parts {
		switch c := part.(type) {
		case TextContent:
			p := &c
			m.Parts[i] = p
			return p, i
		case *TextContent:
			return c, i
		default:
		}
	}
	return nil, -1
}

// reasoningPart is textPart for the reasoning part: it returns the first
// one as a mutable pointer, upgrading a value-held part in place.
func (m *Message) reasoningPart() *ReasoningContent {
	for i, part := range m.Parts {
		switch c := part.(type) {
		case ReasoningContent:
			p := &c
			m.Parts[i] = p
			return p
		case *ReasoningContent:
			return c
		default:
		}
	}
	return nil
}

func (m *Message) Content() TextContent {
	for _, part := range m.Parts {
		switch c := part.(type) {
		case TextContent:
			return c
		case *TextContent:
			return *c
		default:
		}
	}
	return TextContent{}
}

func (m *Message) ReasoningContent() ReasoningContent {
	for _, part := range m.Parts {
		switch c := part.(type) {
		case ReasoningContent:
			return c
		case *ReasoningContent:
			return *c
		default:
		}
	}
	return ReasoningContent{}
}

func (m *Message) ImageURLContent() []ImageURLContent { return PartsOf[ImageURLContent](m) }

func (m *Message) BinaryContent() []BinaryContent { return PartsOf[BinaryContent](m) }

func (m *Message) ToolCalls() []ToolCall { return PartsOf[ToolCall](m) }

func (m *Message) ToolResults() []ToolResult { return PartsOf[ToolResult](m) }

func (m *Message) IsFinished() bool {
	for _, part := range m.Parts {
		if _, ok := part.(Finish); ok {
			return true
		}
	}
	return false
}

func (m *Message) FinishPart() *Finish {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return &c
		}
	}
	return nil
}

func (m *Message) FinishReason() FinishReason {
	for _, part := range m.Parts {
		if c, ok := part.(Finish); ok {
			return c.Reason
		}
	}
	return ""
}

// IsErrorLike reports whether the message finished with an error-style
// banner (a real error, a provider safety refusal or an interrupted
// turn). The TUI renders all three through the same banner path.
func (m *Message) IsErrorLike() bool {
	switch m.FinishReason() {
	case FinishReasonError, FinishReasonContentFilter, FinishReasonInterrupted:
		return true
	default:
	}
	return false
}

func (m *Message) IsThinking() bool {
	if m.ReasoningContent().Thinking != "" && m.Content().Text == "" && !m.IsFinished() {
		return true
	}
	return false
}

func (m *Message) AppendContent(delta string) {
	// Append to the first existing text part only. The sibling helpers
	// (AddToolCall, AppendThoughtSignature, FinishThinking) all return
	// after finding the first match; without that here, a message that
	// ever ends up with multiple text parts would see `delta` appended
	// to every one of them, multiplying the visible response.
	if c, _ := m.textPart(); c != nil {
		c.Text = appendTo(&m.textBuilder, c.Text, delta)
		return
	}
	m.Parts = append(m.Parts, &TextContent{Text: delta})
}

func (m *Message) AppendReasoningContent(delta string) {
	// See AppendContent above - append to the first match only. The part
	// is grown in place: rebuilding it from a handful of named fields
	// silently dropped every other one, so a thought signature or the
	// Responses metadata recorded mid-stream was lost by the delta that
	// followed it.
	if c := m.reasoningPart(); c != nil {
		c.Thinking = appendTo(&m.reasoningBuilder, c.Thinking, delta)
		return
	}
	m.Parts = append(m.Parts, &ReasoningContent{
		Thinking:  delta,
		StartedAt: time.Now().Unix(),
	})
}

func (m *Message) AppendThoughtSignature(signature string, toolCallID string) {
	if c := m.reasoningPart(); c != nil {
		c.ThoughtSignature += signature
		c.ToolID = toolCallID
		return
	}
	m.Parts = append(m.Parts, &ReasoningContent{ThoughtSignature: signature})
}

func (m *Message) AppendReasoningSignature(signature string) {
	if c := m.reasoningPart(); c != nil {
		c.Signature += signature
		return
	}
	m.Parts = append(m.Parts, &ReasoningContent{Signature: signature})
}

func (m *Message) SetReasoningResponsesData(data *openai.ResponsesReasoningMetadata) {
	if c := m.reasoningPart(); c != nil {
		c.ResponsesData = data
	}
}

func (m *Message) FinishThinking() {
	if c := m.reasoningPart(); c != nil && c.FinishedAt == 0 {
		c.FinishedAt = time.Now().Unix()
	}
}

// ThinkingDuration returns how long the thinking phase lasted, or 0 when
// it has not finished. It deliberately reads no clock: an unfinished
// phase has no duration yet, and measuring one here would make every
// caller's render depend on when it ran (#233). A caller that wants the
// elapsed time of a phase still streaming supplies its own reference
// point.
func (m *Message) ThinkingDuration() time.Duration {
	reasoning := m.ReasoningContent()
	if reasoning.StartedAt == 0 || reasoning.FinishedAt == 0 {
		return 0
	}

	return time.Duration(reasoning.FinishedAt-reasoning.StartedAt) * time.Second
}

// FinishToolCall marks a streamed tool call complete. The call is
// updated in place, so every other field it carries (the MCP server it
// belongs to, whether the provider ran it) survives.
func (m *Message) FinishToolCall(toolCallID string) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok && c.ID == toolCallID {
			c.Finished = true
			m.Parts[i] = c
			if m.toolInputID == toolCallID {
				m.toolInputBuilder, m.toolInputID = nil, ""
			}
			return
		}
	}
}

// AppendToolCallInput grows a streaming tool call's input by one provider
// delta. Like AppendContent it appends into a builder rather than
// concatenating, which would copy the whole input received so far on
// every delta, and it updates the call in place so no field is lost.
func (m *Message) AppendToolCallInput(toolCallID string, inputDelta string) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok && c.ID == toolCallID {
			if m.toolInputID != toolCallID {
				m.toolInputBuilder, m.toolInputID = nil, toolCallID
			}
			c.Input = appendTo(&m.toolInputBuilder, c.Input, inputDelta)
			m.Parts[i] = c
			return
		}
	}
}

func (m *Message) AddToolCall(tc ToolCall) {
	for i, part := range m.Parts {
		if c, ok := part.(ToolCall); ok {
			if c.ID == tc.ID {
				m.Parts[i] = tc
				return
			}
		}
	}
	m.Parts = append(m.Parts, tc)
}

func (m *Message) SetToolCalls(tc []ToolCall) {
	// remove any existing tool call part it could have multiple
	parts := make([]ContentPart, 0)
	for _, part := range m.Parts {
		if _, ok := part.(ToolCall); ok {
			continue
		}
		parts = append(parts, part)
	}
	m.Parts = parts
	for _, toolCall := range tc {
		m.Parts = append(m.Parts, toolCall)
	}
}

func (m *Message) AddToolResult(tr ToolResult) {
	m.Parts = append(m.Parts, tr)
}

func (m *Message) SetToolResults(tr []ToolResult) {
	for _, toolResult := range tr {
		m.Parts = append(m.Parts, toolResult)
	}
}

// Clone returns a deep copy of the message with an independent Parts slice.
// This prevents race conditions when the message is modified concurrently.
func (m *Message) Clone() Message {
	clone := *m
	clone.Parts = make([]ContentPart, len(m.Parts))
	for i, part := range m.Parts {
		// A streamed text or reasoning part is held by pointer and grows
		// in place, so the clone needs its own copy: sharing the pointer
		// would let the original's next delta move the clone under its
		// reader. Every other part is a value and copies by assignment.
		switch c := part.(type) {
		case *TextContent:
			copyPart := *c
			clone.Parts[i] = &copyPart
		case *ReasoningContent:
			copyPart := *c
			clone.Parts[i] = &copyPart
		default:
			clone.Parts[i] = part
		}
	}
	// The clone starts its own builders. Sharing them would have two
	// messages appending into one buffer, and the length guard cannot
	// catch that: right after a clone both sides are the same length.
	// Copying the text itself is not needed — the strings the parts
	// already hold stay valid however the original's buffer grows.
	clone.textBuilder = nil
	clone.reasoningBuilder = nil
	clone.toolInputBuilder = nil
	clone.toolInputID = ""
	return clone
}

// ResetStreamedContent removes all parts that were added during streaming
// (text, reasoning, tool calls, finish) so the message is ready for a
// retry. Non-streamed parts (images, binary attachments, tool results,
// shell commands) are preserved.
func (m *Message) ResetStreamedContent() {
	kept := m.Parts[:0]
	for _, part := range m.Parts {
		switch part.(type) {
		case TextContent, *TextContent, ReasoningContent, *ReasoningContent, ToolCall, Finish:
			// Drop streamed parts.
		default:
			kept = append(kept, part)
		}
	}
	m.Parts = kept
}

func (m *Message) AddFinish(reason FinishReason, message, details string) {
	// remove any existing finish part
	for i, part := range m.Parts {
		if _, ok := part.(Finish); ok {
			m.Parts = slices.Delete(m.Parts, i, i+1)
			break
		}
	}
	m.Parts = append(m.Parts, Finish{Reason: reason, Time: time.Now().Unix(), Message: message, Details: details})
}

func (m *Message) AddImageURL(url, detail string) {
	m.Parts = append(m.Parts, ImageURLContent{URL: url, Detail: detail})
}

func (m *Message) AddBinary(mimeType string, data []byte) {
	m.Parts = append(m.Parts, BinaryContent{MIMEType: mimeType, Data: data})
}

func PromptWithTextAttachments(prompt string, attachments []Attachment) string {
	var sb strings.Builder
	sb.WriteString(prompt)
	addedAttachments := false
	for _, content := range attachments {
		if !content.IsText() {
			continue
		}
		if !addedAttachments {
			sb.WriteString("\n<system_info>The files below have been attached by the user, consider them in your response</system_info>\n")
			addedAttachments = true
		}
		if content.FilePath != "" {
			fmt.Fprintf(&sb, "<file path='%s'>\n", content.FilePath)
		} else {
			sb.WriteString("<file>\n")
		}
		sb.WriteString("\n")
		sb.Write(content.Content)
		sb.WriteString("\n</file>\n")
	}
	return sb.String()
}

func (m *Message) ToAIMessage() []fantasy.Message {
	var messages []fantasy.Message
	switch m.Role {
	case User:
		var parts []fantasy.MessagePart
		text := strings.TrimSpace(m.Content().Text)
		var textAttachments []Attachment
		for _, content := range m.BinaryContent() {
			if !strings.HasPrefix(content.MIMEType, "text/") {
				continue
			}
			textAttachments = append(textAttachments, Attachment{
				FilePath: content.Path,
				MimeType: content.MIMEType,
				Content:  content.Data,
			})
		}
		text = PromptWithTextAttachments(text, textAttachments)
		// Include bang-mode shell commands as context for the agent.
		for _, sc := range m.ShellCommands() {
			shellText := fmt.Sprintf("$ %s\n%s\n(exit code %d)", sc.Command, ansi.Strip(sc.Output), sc.ExitCode)
			if text != "" {
				text += "\n\n" + shellText
			} else {
				text = shellText
			}
		}
		// Sub-agent report-backs reach the model as user text even though
		// they never render for the user.
		for _, note := range m.SubagentNotes() {
			if text != "" {
				text += "\n\n"
			}
			text += note.String()
		}
		// Harness context notes likewise: the model reads them, the
		// transcript does not show them.
		for _, note := range m.ContextNotes() {
			if text != "" {
				text += "\n\n"
			}
			text += note.Text
		}
		if text != "" {
			parts = append(parts, fantasy.TextPart{Text: text})
		}
		for _, content := range m.BinaryContent() {
			// skip text attachements
			if strings.HasPrefix(content.MIMEType, "text/") {
				continue
			}
			parts = append(parts, fantasy.FilePart{
				Filename:  content.Path,
				Data:      content.Data,
				MediaType: content.MIMEType,
			})
		}
		messages = append(messages, fantasy.Message{
			Role:    fantasy.MessageRoleUser,
			Content: parts,
		})
	case Assistant:
		var parts []fantasy.MessagePart
		text := strings.TrimSpace(m.Content().Text)
		if text != "" {
			parts = append(parts, fantasy.TextPart{Text: text})
		}
		reasoning := m.ReasoningContent()
		if reasoning.Thinking != "" {
			reasoningPart := fantasy.ReasoningPart{Text: reasoning.Thinking, ProviderOptions: fantasy.ProviderOptions{}}
			if reasoning.Signature != "" {
				reasoningPart.ProviderOptions[anthropic.Name] = &anthropic.ReasoningOptionMetadata{
					Signature: reasoning.Signature,
				}
			}
			if reasoning.ResponsesData != nil {
				reasoningPart.ProviderOptions[openai.Name] = reasoning.ResponsesData
			}
			if reasoning.ThoughtSignature != "" {
				reasoningPart.ProviderOptions[google.Name] = &google.ReasoningMetadata{
					Signature: reasoning.ThoughtSignature,
					ToolID:    reasoning.ToolID,
				}
			}
			parts = append(parts, reasoningPart)
		}
		for _, call := range m.ToolCalls() {
			parts = append(parts, fantasy.ToolCallPart{
				ToolCallID:       call.ID,
				ToolName:         call.Name,
				Input:            call.Input,
				ProviderExecuted: call.ProviderExecuted,
			})
		}
		messages = append(messages, fantasy.Message{
			Role:    fantasy.MessageRoleAssistant,
			Content: parts,
		})
	case Tool:
		var parts []fantasy.MessagePart
		for _, result := range m.ToolResults() {
			var content fantasy.ToolResultOutputContent
			if result.IsError {
				content = fantasy.ToolResultOutputContentError{
					Error: errors.New(result.Content),
				}
			} else if result.Data != "" {
				if stringext.IsValidBase64(result.Data) {
					content = fantasy.ToolResultOutputContentMedia{
						Data:      result.Data,
						MediaType: result.MIMEType,
					}
				} else {
					content = fantasy.ToolResultOutputContentText{
						Text: mediaLoadFailedPlaceholder,
					}
				}
			} else {
				content = fantasy.ToolResultOutputContentText{
					Text: result.Content,
				}
			}
			parts = append(parts, fantasy.ToolResultPart{
				ToolCallID: result.ToolCallID,
				Output:     content,
			})
		}
		messages = append(messages, fantasy.Message{
			Role:    fantasy.MessageRoleTool,
			Content: parts,
		})
	default:
	}
	return messages
}
