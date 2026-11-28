# Security

## Reporting a vulnerability

Please report a vulnerability privately, not in a public issue or pull request. Use GitHub's private
vulnerability reporting: on the repository's Security tab, choose "Report a vulnerability". (The
repository owner turns this on in the repository's settings; if you don't see the button, open an
issue that asks for a private way to report, and say nothing about the problem itself.)

Say which version you found it in (`zoidberg --version`, or the module version in your `go.mod`),
what you did, what happened and what you expected. A way to reproduce it is the most useful part.

## What to expect

You'll get a reply, and a fix or an answer for why there isn't one, as soon as the maintainers can
manage; there is no promised time. A fix is released as a new version, and its notes in
[Upgrading](docs/upgrading.md) say what to do.

## What counts

zoidberg runs commands and talks to databases, servers and secret stores with the permissions of
whoever runs it, so these matter most: a secret appearing in output, in the run history or in
the audit log; a rule, plan, confirmation or window that can be got around; a lock or state file that
two runs can both think they hold; and a command or query built from input in a way that lets the
input change it. [Secrets](docs/guides/secrets.md) says what zoidberg keeps out of its output and how.
