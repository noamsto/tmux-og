// Package controlmode parses and builds tmux control-mode (tmux -C) traffic.
// It imports only the standard library; stdlib_test.go enforces that, so the
// module can be vendored without pulling in anything else.
//
// It holds:
//
//   - Parser: ParseLine and Unescape turn one protocol line into a Line.
//   - Reader: NewReader frames a byte stream into Lines, folding each guarded
//     %begin ... %end/%error block into one terminal Line and bounding line
//     and body size (MaxLine, MaxBody).
//   - Encode: SendKeysArgs builds hex send-keys commands for input bytes.
//   - Layout and rebalance: parsing, checksumming and rebalancing of tmux
//     layout strings.
//
// # Mapping from houston's tmux.ControlEvent
//
// houston's ParseControlLine returns a ControlEvent with one of 14 types. The
// equivalents here, as verified by the houston-* streams in testdata:
//
//	| houston EventType        | Line.Kind                | Notes                                                    |
//	|--------------------------|--------------------------|----------------------------------------------------------|
//	| EventOutput              | Output                   | Pane = pane id, Data = unescaped payload                 |
//	| EventExtendedOutput      | Output                   | folded into Output; the pause age is dropped             |
//	| EventBegin               | Begin (ParseLine only)   | the Reader consumes it as a block opener                 |
//	| EventEnd                 | End                      | Reader: the closed block; top-level stray guard is Other |
//	| EventError               | Error                    | as End                                                   |
//	| EventWindowAdd           | WindowAdd                | Args[0] = window id                                      |
//	| EventWindowClose         | WindowClose              | Args[0] = window id                                      |
//	| EventWindowRenamed       | WindowRenamed            | Args[0] = window id, Data = name                         |
//	| EventSessionChanged      | SessionChanged           | Args[0] = session id, Data = name                        |
//	| EventSessionsChanged     | Other                    | no equivalent kind                                       |
//	| EventPaneModeChanged     | Other                    | no equivalent kind                                       |
//	| EventPause               | Pause                    | pane id in Args[0], not Pane                             |
//	| EventContinue            | Continue                 | pane id in Args[0], not Pane                             |
//	| EventData                | Other                    | see below                                                |
//
// Field mapping: PaneID is Line.Pane (Output only; Pause and Continue carry it
// in Args[0]), WindowID is Args[0], CmdNumber is Args[1] of a ParseLine Begin,
// End or Error (the three guard fields are time, command number, flags), and
// Data is Line.Data (a []byte).
//
// Behavioural differences:
//
//   - No control-mode introducer handling: a line starting with "\x1bP1000p"
//     does not begin with '%', so it is Other here, not a Begin. Strip it
//     before feeding the Reader.
//   - Pane ids are not validated. "%pause abc" and "%pause %0';kill-server;'x"
//     parse as Pause with the raw token in Args; the consumer must check the
//     id before building a command from it.
//   - Verbs with no Kind here (%sessions-changed, %pane-mode-changed) arrive as
//     Other with no payload.
//   - %extended-output is folded into Output; houston keeps a separate type.
//   - EventData (a line that is not a notification) is Other at top level, and
//     only the Reader exposes a block's lines, as the Data of its End or Error
//     Line. Other carries no text.
//   - A Reader block yields one Line whose Args is the %begin time only; use
//     ParseLine to see the command number.
//
// # Versioning
//
// The module is tagged controlmode/vX.Y.Z. The first tag is controlmode/v0.1.0,
// created after the extraction merges.
package controlmode
