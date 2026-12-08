# Peers

> [!NOTE]
> This document was designed for both humans and agents.

`harness peers` lists the Claude Code sessions running on this machine and
delivers messages to them; a running Harness server advertises itself the
same way, so those sessions can message Harness back. It is the counterpart
of the presence registry Harness instances use among themselves: the same
coordination, across tools, on one machine.

Claude Code binds an inbox socket for every session with cross-session
messaging enabled, and publishes a record naming it. Harness reads that
record to find a session and writes one JSON line into that session's
socket. In the other direction Harness publishes its own record and binds
its own inbox. Nothing either way leaves the machine.

### Hot facts

- `harness peers list` names every live Claude Code session, its status, and
  its working directory; `--json` for machine-readable output
- `harness peers send <session> <message>` delivers one message
- A message is plain text: it cannot approve a permission prompt in the
  receiving session, and a command inside it does not run there
- Sessions are addressed by name, PID, inbox socket path, or a unique
  substring of a name or working directory
- Sending needs no configuration; `--self` answers the session that ran you,
  for use from a hook or a Bash command
- A running Harness server is itself a peer: Claude Code sessions see it in
  their own listing and can message it, which lands in a Harness session as
  a prompt

### Listing sessions

```
$ harness peers list
api-worker            idle  /home/you/git/api
harness-kontainer     idle  /home/you/git/kontainer
migration             busy  /home/you/git/migrations
```

Claude Code writes one record per session under
`<config dir>/sessions/<pid>.json`, naming the session's inbox socket in
`messagingSocketPath`. A record is reported while its process runs and its
socket exists, so a record left behind by a session that exited uncleanly is
skipped. `CLAUDE_CONFIG_DIR` relocates the directory.

### Sending a message

```
$ harness peers send api-worker "The schema migration finished; rebasing on main is safe now"
Delivered to api-worker (/home/you/git/api)
```

Without a message argument the text is read from stdin, which keeps long
messages off the shell's quoting rules:

```
$ harness peers send api-worker < notes.md
```

The sender is `harness`; `--from` names it something else. Names are
restricted to letters, digits and `%:_/.-`, the shape a Claude Code session
accepts.

### Answering the session that ran you

A Claude Code session exports its own inbox socket to the commands it runs:

- `CLAUDE_CODE_MESSAGING_SOCKET` is that socket
- `CLAUDE_CODE_MESSAGING_TOKEN` is its peer token

`harness peers send --self "<text>"` writes to that socket, with the token
in an auth line first. A session delivers a message from its own child
process even when its inbound default would hold a message from a stranger,
so a hook or a Bash command is the reliable way to answer without an
approval dialog.

### Reaching Harness from Claude Code

A Harness server publishes itself as a peer while it serves. On start it
binds an inbox socket next to the ones Claude Code sessions bind
(`<runtime dir>/cc-socks/harness-<pid>.sock`) and writes
`sessions/<pid>.json`, naming this process, its working directory, its
session, and whether its agent is mid-turn. Both artifacts are private to
the user, and both are removed when the server shuts down.

A message arriving on that socket is delivered into the workspace the record
names: the session a client is viewing, or a new session titled after the
sender when nobody is attached. It arrives as a prompt that says who sent it
and that another agent, not the user, is speaking, so the model answers it
rather than treating it as the user's consent. The agent can answer with
`harness peers send <address> "<text>"`, which the prompt spells out.

The advertisement is per process, so a machine running several workspaces
advertises the one a client is viewing: the name follows the workspace, and
a switch renames the listing (Claude Code reports the rename to its sessions
as a name change, so they do not address a name it no longer answers to).

Registration is Linux only: a Claude Code session validates a peer record
against a process start time and pid domain read from `/proc`, and a record
it cannot validate is dropped. Elsewhere the server logs why it does not
advertise itself, `harness peers` still works in the other direction, and
nothing is written to the machine.

`options.disable_peer_registration` (or `HARNESS_DISABLE_PEER_REGISTRATION`)
turns the advertisement off entirely: the process publishes no record and
binds no socket, so no Claude Code session can message it, while `harness
peers` keeps working outwards.

A harness process that dies without shutting down leaves a record and a
socket behind. The next one to advertise removes any of its own artifacts
whose process is gone, and never touches a record a Claude Code session
wrote.

### What a session does with a message

Claude Code decides per message whether to deliver, hold for approval, or
drop it, controlled by `crossSessionInbound` in its own settings and by both
sessions' permission modes. When no setting applies, a session that prompts
for permissions delivers the message, and a session that bypasses permission
prompts holds it for approval unless the sender identifies itself as
bypassing too.

Harness reports delivery, not acceptance: the receiving session acknowledges
nothing, so a message can be held or dropped after `harness peers send`
returns. Check the receiving session when a message matters.

Messages are refused before they leave when they are empty, larger than the
megabyte a receiving inbox accepts, or addressed at a session that is no
longer live.

### From an agent

An agent running in Harness is told that `harness peers` exists and reaches
sessions by running it, so the list is fetched when it is needed rather than
carried in every request.
