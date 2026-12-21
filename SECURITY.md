# Security policy

Stoplog sits between an agent and its model provider, so a flaw in it matters. Please report problems privately before you publish them.

## Reporting a vulnerability

Use GitHub's private form: [report a vulnerability](https://github.com/o7k7/stoplog/security/advisories/new). Please do not open a public issue.

Include, as far as you can:

- the version (`stoplog version`) and how you run it (binary, Docker image or from source)
- the settings that matter, especially `FAIL_CLOSED_TYPES`
- the steps or the request that shows the problem
- what an attacker could do with it

Remove real API keys and personal data first.

## What happens next

- You get a first reply within 7 days.
- If the problem is confirmed, you are told what will be fixed and roughly when.
- The fix is published in a new release with a security advisory, which credits you if you want.
- Please keep the details private until the fix is out, or for 90 days after your report, whichever comes first.

Stoplog is maintained by one person and has no bug bounty.

## Supported versions

Only the [latest release](https://github.com/o7k7/stoplog/releases/latest) gets security fixes.

## What counts

Examples of problems to report:

- a tool call that gets past a check whose finding type is listed in `FAIL_CLOSED_TYPES`
- API keys or full tool arguments ending up in the log, in the events file or at the control plane
- a request or response that crashes the proxy or makes it hang
- a tampered release archive or container image

The paid control plane and detection are not in this repository. Report problems in them the same way.

## Known limits

These are documented behaviour. A normal issue is fine for them:

- Findings are logged and the traffic is let through, unless you list the finding type in `FAIL_CLOSED_TYPES`.
- A check that runs out of its 8 ms budget lets the traffic through, unless `detection_skipped` is listed there.
- Tool calls that the provider runs itself (web search, code interpreter, hosted MCP) are not checked.
- The proxy has no login. It listens on `127.0.0.1` by default. The Docker image listens on every interface inside its container, so publish its port only where you trust the network.
