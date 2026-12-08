# Peers

> [!NOTE]
> This document was designed for both humans and agents.

`harness peers` lists and messages the agent sessions running on this
machine. A harness instance is one of them: it advertises itself from the
moment it opens, receives what another session sends it, and answers. Claude
Code sessions are the other kind, and they speak the same protocol, so one
listing and one transport serve both directions.

Nothing either way leaves the machine.

### Hot facts

- `harness peers list` names every live agent session, its status, its kind
  and its working directory; `--json` for machine-readable output
- `harness peers send <session> <message>` delivers one message
- An agent sends with the `peer` tool: action `list`, then action `send`
- A message is plain text: it cannot approve a permission prompt in the
  receiving session, and a command inside it does not run there
- Sessions are addressed by name, PID, inbox socket path, or a unique
  substring of a name or working directory
- An interactive instance and a `harness server` both advertise, so a
  process is reachable from the moment it opens, not only while serving
- `options.disable_peer_registration` (or `HARNESS_DISABLE_PEER_REGISTRATION`)
  turns the advertisement off, while `harness peers` keeps working outwards
- A sender that is itself advertised names its own inbox as the reply
  address, so answering a message takes one call
- `--self` answers the Claude Code session that ran you, for use from a hook
  or a Bash command

### Listing sessions

```
$ harness peers list
api-worker            idle  /home/you/git/api
harness-kontainer     idle  /home/you/git/kontainer
migration             busy  /home/you/git/migrations
```

Each session publishes one record under `<config dir>/sessions/<pid>.json`,
naming the inbox socket it listens on. A record is reported while its
process runs and its socket exists, so a record left behind by a session
that exited uncleanly is skipped. `CLAUDE_CONFIG_DIR` relocates the
directory.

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

The sender is this process's own peer address when it publishes a record,
and `harness` otherwise; `--from` names it something else. Names are
restricted to letters, digits and `%:_/.-`, the shape a receiving session
accepts, which is also the shape of an inbox address.

### Being reached

Every harness instance publishes itself while it runs. It binds an inbox
socket next to the ones Claude Code sessions bind
(`<runtime dir>/cc-socks/harness-<pid>.sock`) and writes
`sessions/<pid>.json`, naming this process, its working directory, the
session it is viewing, and whether its agent is mid-turn. Both artifacts are
private to the user, and both are removed when the process shuts down.

A message arriving on that socket is delivered into the workspace the record
names: the session the user is viewing, or a new session titled after the
sender when nobody is viewing one, so an idle instance is answered rather
than ignored. It arrives as a prompt that says who sent it and that another
agent, not the user, is speaking, so the model answers it rather than
treating it as the user's consent.

A message to a process that has exited fails on connect, within the send
timeout, and says so: nothing is queued for a departed peer.

The advertisement is per process, so a machine running several workspaces
advertises the one a client is viewing: the name follows the workspace
(`harness-<directory>`), and a switch renames the listing (Claude Code
reports the rename to its sessions as a name change, so they do not address
a name it no longer answers to).

Registration is Linux only: a peer record is validated against a process
start time and pid domain read from `/proc`, and a record that cannot be
validated is dropped. Elsewhere the process logs why it does not advertise
itself, `harness peers` still works outwards, and nothing is written to the
machine.

A harness process that dies without shutting down leaves a record and a
socket behind. The next one to advertise removes any of its own artifacts
whose process is gone, and never touches a record another agent wrote.

### What the receiving session does with it

A harness instance dispatches the message into the session's agent loop the
way a typed prompt is dispatched, so a message arriving mid-turn joins the
run's queue and is answered when the turn ends.

A Claude Code session decides per message whether to deliver, hold for
approval, or drop it, controlled by `crossSessionInbound` in its own
settings and by both sessions' permission modes. When no setting applies, a
session that prompts for permissions delivers the message, and a session
that bypasses permission prompts holds it for approval unless the sender
identifies itself as bypassing too.

A harness instance acknowledges the delivery; a Claude Code session
acknowledges nothing, so a message to one can be held or dropped after
`harness peers send` returns. Check the receiving session when a message
matters.

Messages are refused before they leave when they are empty, larger than the
megabyte a receiving inbox accepts, or addressed at a session that is no
longer live.

### From an agent

A running agent sends with the `peer` tool rather than a shell command:
`list` names the live sessions with their status, kind and directory, and
`send` delivers one message, addressed by name, pid or a unique part of a
name or directory, reporting whether it reached the addressee's inbox. The
list is fetched when it is needed rather than carried in every request.
