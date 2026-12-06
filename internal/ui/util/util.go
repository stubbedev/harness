// Package util provides utility functions for UI message handling.
package util

import (
	"time"

	tea "charm.land/bubbletea/v2"
)

type Cursor interface {
	Cursor() *tea.Cursor
}

func CmdHandler(msg tea.Msg) tea.Cmd {
	return func() tea.Msg {
		return msg
	}
}

func ReportError(err error) tea.Cmd {
	return CmdHandler(NewErrorMsg(err))
}

type InfoType int

const (
	InfoTypeInfo InfoType = iota
	InfoTypeSuccess
	InfoTypeWarn
	InfoTypeError
	InfoTypeUpdate
)

func NewInfoMsg(info string) InfoMsg {
	return InfoMsg{
		Type: InfoTypeInfo,
		Msg:  info,
	}
}

func NewWarnMsg(warn string) InfoMsg {
	return InfoMsg{
		Type: InfoTypeWarn,
		Msg:  warn,
	}
}

func NewErrorMsg(err error) InfoMsg {
	return InfoMsg{
		Type: InfoTypeError,
		Msg:  err.Error(),
	}
}

func ErrorMsgOrNil(err error) tea.Msg {
	if err == nil {
		return nil
	}
	return NewErrorMsg(err)
}

func ReportInfo(info string) tea.Cmd {
	return CmdHandler(NewInfoMsg(info))
}

func ReportWarn(warn string) tea.Cmd {
	return CmdHandler(NewWarnMsg(warn))
}

func ReportAgentBusy(doing string) tea.Cmd {
	return ReportWarn("Agent is busy, please wait before " + doing + "...")
}

type (
	InfoMsg struct {
		Type InfoType
		Msg  string
		TTL  time.Duration
	}
	// ClearStatusMsg clears the status message that was posted with the
	// given generation. A clear whose generation is stale - the message
	// it was armed for has since been replaced - is ignored, so a later
	// message keeps the TTL it was given.
	ClearStatusMsg struct {
		Generation uint64
	}
)

// IsEmpty checks if the [InfoMsg] is empty.
func (m InfoMsg) IsEmpty() bool {
	var zero InfoMsg
	return m == zero
}

// IsError reports whether the message reports a failure. Errors are the
// one severity that must not expire: the status bar keeps them until they
// are dismissed or the next turn succeeds.
func (m InfoMsg) IsError() bool {
	return m.Type == InfoTypeError
}
