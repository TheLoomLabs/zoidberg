# Known limitations

- **Linux and macOS only.** Other systems aren't supported or tested: the run lock uses
  `flock`, and commands and scripts run through a Unix shell.
- **Interrupts.** The first SIGINT (Ctrl-C), SIGTERM or SIGHUP (a dropped ssh session) cancels
  the run's context: a running shell command is killed, the step is recorded as failed, the
  tool exits 130, 143 or 129, and `--resume` continues from it. A Go step stops only if it
  watches its context. A second signal kills the tool at once; the step it interrupted gets no
  audit line, and `--resume` checks it again. A signal the tool started with ignored stays ignored:
  `nohup tool ...` keeps running when the ssh session drops, and so does a background job
  (`tool &`) in a script on SIGINT.
- **Child processes.** Commands run in the tool's process group, so a terminal Ctrl-C reaches
  them and their children, and terminal prompts such as `sudo` and `ssh` work. A signal sent
  only to the tool's process, or a step's timeout, stops the running command and every
  process it started that is still its descendant. Two kinds keep running: processes the
  tool can't signal, such as what `sudo` runs, and ones that left the tree, such as a daemon.
- **Starting services.** A step may start a background process; the step finishes at most
  one second after its command exits, and the process keeps running. Its output pipes are
  closed at that point, so a leftover process that writes to stdout or stderr is killed by
  SIGPIPE. Redirect a service's output, for example to a log file.
- **Secrets.** A system's `Config` (a field of `cli.System`) is for non-secret settings only; resolve secrets from references in
  steps. `op://` references need the 1Password CLI (`op`), and have only been tested against
  a stand-in for it so far. `vault:` references need the Vault CLI (`vault`) and are tested
  against a real Vault dev server.

- **Shared state** is tested against versitygw, an S3 server that answers the conditional
  writes the lock needs as AWS documents. AWS S3, Cloudflare R2 and MinIO themselves have not
  been tried; the guide says what to check on yours.
