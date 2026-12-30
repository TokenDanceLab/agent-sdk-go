# Roadmap

These are proposed milestones. Each should be useful to an application
on its own.

## Connect a model

Run the same stock lookup with a real model adapter and the offline example.
Keep provider configuration in the adapter. Exercise a text-only answer,
a tool call, malformed output and a cancelled stream. Report any model
requests and tool effects separately.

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
