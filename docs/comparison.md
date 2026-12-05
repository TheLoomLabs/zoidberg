# How zoidberg compares

zoidberg is for one kind of work: an operational process that is odd, rare or risky enough that
people follow a runbook for it. A database failover, a customer migration, a certificate
rotation, a one-time cutover. You write it once in Go, and the tool it becomes checks before it
changes anything, can be stopped and resumed, and records who ran what and why. ([Concepts](concepts.md)
is the model on one page.)

Other tools are better at other jobs. This page says what each is for, where it beats zoidberg,
where zoidberg fits, and how they work together. What it says about other tools comes from their
own documentation as of November 2026; if a detail matters to your decision, check the project's
current docs.

| | Made for | Reach for zoidberg instead when |
|---|---|---|
| [Terraform and OpenTofu](#terraform-and-opentofu) | Declaring infrastructure and converging it to match | the work is a procedure, with order, pauses and people in it |
| [Ansible](#ansible) | Configuring many machines the same way | the process crosses systems, asks a person, or must be resumed after a failure |
| [Rundeck](#rundeck) | A shared place to run, schedule and permission jobs | you want the process in Go, with tests and code review, and no server |
| [Temporal and Airflow](#temporal-and-airflow) | Long-running workflows and scheduled data pipelines | the process runs a few times a year, by an operator, from a terminal |
| [Shell scripts](#shell-scripts) | Quick glue | the script needs to be safe to run twice and leave a record |
| [A wiki runbook](#a-wiki-runbook) | Explaining what to do | you want the runbook to run, and to stay true |

## Terraform and OpenTofu

Terraform describes infrastructure in a declarative language and makes the real world match it.
It keeps a state, shows a plan, and applies it. Terraform's releases after 1.5.x use
HashiCorp's Business Source License. OpenTofu is a fork of the last release under the Mozilla
Public License 2.0, announced by the Linux Foundation in 2023, and it stays under the MPL.

**Where it is better.** For creating and changing cloud resources it is far better than
zoidberg: a large ecosystem of providers, dependency ordering, and a model that knows what should
exist. zoidberg has no model of desired state. It only runs the checks you write.

**Where zoidberg fits.** Many operational processes are not "make this resource exist". They are
"promote the replica, wait for lag to reach zero, repoint the application, tell the customer".
That is an ordered procedure with decisions, pauses and side effects that no plan can describe,
and it can fail halfway. zoidberg is for that.

**Together.** A step can run Terraform, so that an infrastructure change is one step in a process
that also has a confirmation before it and a manual step after it. The check needs care.
`terraform plan -detailed-exitcode` exits 0 when nothing would change, 2 when something would,
and 1 on an error. A [shell step](guides/executors.md#shell-commands) reads every non-zero exit
as "not done", so it would take an error, such as expired credentials, for pending changes and
go on to apply. A [script step](guides/script-steps.md) reads 0 as done, 1 as not done and
anything else as an error, so a small script can map Terraform's codes onto those:

```sh
case "$1" in
check)
	terraform plan -input=false -detailed-exitcode -out=tf.plan
	case $? in 0) exit 0 ;; 2) exit 1 ;; *) exit 3 ;; esac
	;;
apply)
	terraform apply tf.plan
	;;
esac
```

The check writes `tf.plan`, a local file that the apply then uses; it changes no infrastructure. Put that in an executable file that starts with `#!/bin/sh` and use it as the step's `Path`.
`-input=false` makes a missing variable fail the check, since a script step has no one to answer
Terraform's prompt.

## Ansible

Ansible runs tasks, written as YAML playbooks, on many machines over SSH, with no agent to
install on them (they need Python, which most systems have). Its modules are designed to be
idempotent where possible, so a playbook can be run again. It is a good fit for configuring and
patching a fleet.

**Where it is better.** Configuring many hosts. It has modules for a very large range of
software and systems, an inventory of hosts, and a community that has solved most host-level
problems already.

**Where zoidberg fits.** A process with a person in it, or one whose steps span a database, an
API and a few hosts, is awkward as a playbook. A playbook run that stops partway doesn't keep a
position to resume from. zoidberg saves its progress after every step, asks a person when a step
needs one, and refuses to run twice at once.

**Together.** Wrap `ansible-playbook` in a step when the work on the hosts is already a playbook,
and use zoidberg for the order around it. zoidberg's [SSH steps](guides/ssh.md) can also run a
command on a host directly.

## Rundeck

Rundeck is an open source (Apache 2.0) runbook automation service with a web console, a command
line and an API. PagerDuty sells commercial editions built on it; their names have changed over
the years (Rundeck Enterprise, Process Automation, Runbook Automation), so check which edition a
page describes. It runs jobs on nodes, on a schedule or on demand, with access control and a log
of every execution.

**Where it is better.** It is a shared service. Operators who don't write code can run an
approved job from a browser, jobs can be scheduled, and the whole team sees one list of jobs and
their history. zoidberg has no web interface and no scheduler of its own; a run starts from a
terminal, or from cron or CI.

**Where zoidberg fits.** zoidberg has no server to run. A process is Go code in your repository,
reviewed like any other code, with tests that run it without touching a real system. Its plans,
approvals, rules and maintenance windows are part of the tool itself, and run history can live in
a bucket the team already has.

**Together.** A job in a job runner can call a zoidberg tool, and `--output json` and the exit
codes are meant for that. See [Running from CI, cron and bots](guides/ci-cron-and-bots.md).

## Temporal and Airflow

Temporal is an open source platform for durable execution. You write workflows as ordinary code
in one of its SDKs (including Go), workers run it, and the Temporal service records the history
so a workflow survives crashes and outages. Apache Airflow orchestrates scheduled batch
workflows, which you define as Python DAGs.

**Where they are better.** They are infrastructure for running many workflows, over a long time,
for an application or a data platform: queues, timers that last for weeks, scale, a UI over
running workflows. If the process is part of a product, one of them is the right place for it.

**Where zoidberg fits.** They need a service (Temporal) or a scheduler and database (Airflow) to
run. For a procedure an operator runs a few times a year, that is more than the problem needs.
zoidberg is a command-line tool: it runs where you run it, keeps its state in a directory or a
bucket, and has a person at the terminal who can answer a question.

## Shell scripts

A script is the fastest way to get something done, and often the right one.

**Where it is better.** It is quick to write, and everyone can read it.

**Where zoidberg fits.** Scripts tend to grow the same things: a check so it can run twice, a
note of how far it got, a lock, a log, a question before the dangerous part. zoidberg provides
those. A script you already have can become a step, with parameters and secrets passed to it as
environment variables. See [Script steps](guides/script-steps.md).

## A wiki runbook

A page of instructions is the cheapest process there is, and for something done once a year it is
often enough.

**Where it is better.** It costs nothing to write and anyone can edit it.

**Where zoidberg fits.** A runbook goes out of date without anyone noticing, and nothing records
that a step was done. You can start from the runbook you have: `zoidberg new ... --from` turns a
Markdown runbook into an action with one manual step per step, which asks the operator, records
the answer, and can be replaced one step at a time by code. (A shell script becomes one step for each
command: [Starting from a script](guides/from-a-script.md).) `<tool> runs report` shows which
manual step takes the most time, so you know what to automate next. See [Starting from a
runbook](guides/from-a-runbook.md).

## What zoidberg does not do

- It does not know the desired state of a system. A step's check says whether that step's effect
  is in place, and that is all it knows.
- It has no web interface, no scheduler and no central server. Something else starts a run.
- It runs on Linux and macOS, not Windows, and a tool is a Go program.
- Its API can still change between releases; [Upgrading](upgrading.md) says what each one needs.
