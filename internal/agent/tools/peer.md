The other agent sessions on this machine: list them, and message one.

A message you send arrives as text from another agent, never as a prompt from
the user of that session, so it cannot approve their permission prompts and a
command inside it does not run for them. Reach a sibling when a change of
yours breaks or unblocks its work, and answer one that messages you: such a
message carries the sender's address, so replying is one call.

`list` names every live session on this machine with its status, its kind (a
harness instance or another agent such as Claude Code) and the directory it
works in. `send` delivers one message, addressed by name, pid, inbox socket
path, or a unique substring of a name or working directory, and reports
whether it reached the addressee's inbox.

Delivery is what `send` reports, not acceptance: the receiving session decides
per message whether to deliver, hold for approval or drop it, and acknowledges
nothing. Check the receiving session when a message matters.
