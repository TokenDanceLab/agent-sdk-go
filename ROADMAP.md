# Roadmap

These are proposed milestones. Each should be useful to an application
on its own.

## Make a running turn observable and steerable

Start with a host that needs to distinguish tool progress, a change of
direction and a new task. Keep queue storage and UI decisions in the host.

- Emit ordered events for model steps, tool requests, receipts and the final
  outcome. Give a cancelled run one terminal event. Keep provider continuation
  data out of events.
- Treat a correction such as “use the other file” as steering. Apply it at
  the next safe decision point, including when it arrives during context
  preparation. Never replay an operation to insert a correction retroactively.
- Treat “summarize the changes afterwards” as a follow-up. Wait for a natural
  stop and keep the follow-up pending on cancellation or an uncertain write.
- Test these cases with deterministic decisions and a blocked tool. Verify
  message order, one receipt per dispatched operation and no extra request
  when the queue is empty.

## Support an editor over ACP

Offer `tdagent acp` as an optional command that uses the same turn loop.
Keep the embedded Go package independent of process management.

- An editor can initialize and disconnect without a model key, a model
  request or a file write. Only protocol messages go to standard output.
- A session receives a working directory. Restrict file access to that
  directory and test symbolic links that lead outside it. Start with
  read-only tools.
- Before enabling writes, show the exact proposed operation, support a
  one-time approval or rejection, and verify that cancellation while
  awaiting approval leaves the file unchanged.
- Test cancellation and end of input with a child process still running.
  Advertise only the capabilities the adapter can demonstrate.

## Recover a turn

Introduce persistent execution only alongside a working recovery example.
Stop the process before a write, after a write but before its acknowledgement,
and after a receipt is recorded. Require a restart to identify the original
operation and to avoid resending an unconfirmed write. Verify that stale
permissions cannot authorize later calls.
