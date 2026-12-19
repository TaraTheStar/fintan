# Security policy

## Reporting a vulnerability

Please report security issues **privately**. Do not open a public issue, PR,
or discussion thread for anything that looks like a vulnerability.

Two ways to reach the maintainer:

1. **GitHub private vulnerability reporting** (preferred): on the repo, click
   **Security → Report a vulnerability**. This opens a private advisory only
   the maintainer can see.
2. **Email**: <TaraTheStar@proton.me>. PGP is not offered; if you need
   encrypted transport, say so in a first email and we'll arrange a key
   exchange.

Please include what happens and what it allows, how to reproduce it, the
output of `fintan version`, and whether you would like credit. Leave out
anything real people have said to a box.

## Scope

In scope:

- One person reading or changing what is another's: conversations, memory,
  calendars, secrets, kept files, containers.
- Anything done without the passkey touch it should have needed, or with a
  touch whose sentence said something else.
- A device limited to some personas reaching past them.
- A conversation, or a secret no task was given, readable from the box's
  disk or its log.
- A container reaching the host, a host nobody approved, the home network,
  or another container; or reading a login or an SSH key it was given the
  use of.
- Script running in the page, whatever put it there: an answer, a fetched
  page, a calendar, a file.
- Somebody who has not joined making the box fail or fall silent with few
  requests.

Out of scope:

- What [Limits](docs/limits.md) says is so by decision. What
  they get wrong, or leave out, is in scope.
- A persona talked into something by a page it read, where everything it
  did was within what its person had granted. Getting past the grants is in
  scope.
- Issues that need the operator's access to the machine, beyond reading a
  disk that was taken.
- Faults in the model server, the search service, podman or the browser.

## Disclosure

We aim to acknowledge reports within 7 days and to ship a fix or a plan
within 30 days for confirmed issues. Timelines are negotiable for complex
ones; please say so in your report.
