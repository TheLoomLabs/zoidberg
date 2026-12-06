# A step another person confirms

Some steps are not the operator's to answer. A failover has a step only the DBA on call may do ("promote the replica in
the console"), or one that wants a second pair of eyes ("check the dashboard shows no writes"). Without this, the
operator types `yes` to every [manual step](manual-steps.md) themselves. With it, a target's rules hand the step to
someone else: the run says who must confirm and how, and waits; that person confirms from their own terminal; the run
goes on. The history and the [change record](run-history.md) name both people.

## Asking for it

The demand is a rule of the target, so production can have it and staging not, and the author of the action
doesn't have to know. In the [targets file](../reference/targets-file.md#a-confirm-rule):

```json
{"targets": {"prod": {"rules": {"confirm": [
  {"actions": ["db cluster failover"], "steps": ["promote"], "groups": ["dba"], "other": true}
]}}}}
```

- `actions` and `steps` say which manual steps and gates. A rule that leaves them out covers every manual step and
  gate. The first rule that covers a step decides.
- `users` and `groups` say who may confirm. `other: true` says the person running the process may not.
- A step name that none of the rule's actions has, such as `"steps": ["promot"]`, refuses the run (exit 2) before any
  step, and `check` and `rules explain` say so, with the nearest name (`did you mean "promote"?`): a rule that handed
  nothing off would let the person running the process answer. It is judged per rule: the actions are those it names,
  with the actions under a system or resource it names, or all of them when it names none. A name is a step of an
  action when the run has it, or when the action builds it with the values `lint` builds it with, with each yes/no
  parameter turned on, or with each of a parameter's other `Choices`, one parameter at a time. So a step that only
  some runs have is fine when a yes/no parameter or a choice adds it. A step that only a free-text value makes
  (`"deploy-" + host`) can't be named: give the parameter `Choices`, or name a step the action has for its default
  values. Where an action can't be built for those values at all (its `Build` refuses a placeholder, or panics), the run
  goes on and says in a warning that the name isn't a step of this run; `check` and `rules explain` show it as a
  note. A rule that names no actions looks at every action, so one such action turns a typo in it into that
  warning for every run, not a refusal: give the action `Choices` or defaults its `Build` accepts.
- A step of an action that another [uses](composing-processes.md) is held to the rules of the action it is of, and
  to the rules of the action that is run: a rule on `db replica promote` also holds when `db cluster failover`,
  made of it, is run. In a rule for the action that is run, the step is named as that run names it (`standby/promote`).
- A person who is allowed to answer, and who needn't be another person, is asked as before: the step is handed off
  only when the person running it is not who the rule allows. `config show` lists the rules.

## What happens

```text
$ tool --target prod db cluster failover --standby db2
...
awaiting    promote
    Promote the replica in the console.
    waiting for group dba, not carol to confirm it
    they type: tool runs confirm 7f3c2a10-... promote
```

The run writes an `awaiting` line to its history and waits for an answer to appear there, up to `--confirm-wait`
(15 minutes when left out). If it comes, the run goes on. If not, the run stops with exit code 3, "needs a person",
and `--resume` continues it. `--confirm-wait 0` stops at once.

The other person runs the command the message shows:

```text
$ tool runs confirm 7f3c2a10 promote
run         7f3c2a10-...
action      db cluster failover on target prod
values      standby=db2
run by      carol, waiting since 14:02:11
manual step   promote
    Promote the replica in the console.
Type yes to confirm; anything else leaves it waiting:
```

`runs confirm` first shows what is being confirmed, then checks that:

- the step is waiting in that run (it was not answered, and the run handed it to someone else);
- you are who the rule allows, and are not the person running it when the rule says so;
- this tool's action is the one that is waiting: it rebuilds the steps with the run's values and compares their
  fingerprint with the one the run recorded. A tool built from a changed action refuses ("not the one that is waiting"),
  so nobody confirms blind. It refuses too when it can't check: the steps can't be built with the run's values, or the
  run is from a version that didn't record its steps.

Several people confirming at once each write a line, and the step is answered once; the run goes on with the first.

Then it asks you to type `yes`. `--yes` skips the question, never the checks. Without a terminal and without `--yes` it
exits 3. A refusal is written to the history like any other refusal of the rules, and exits 9.

`runs decline RUN STEP --reason WHY` stops the run as failed ("declined by dana: the dashboard still shows writes",
exit 1). `--resume` asks again, except that a decline written after the run stopped is reported by the first `--resume`
(it stops there with the decline), and the next `--resume` asks again.

A confirmation can come after the run stopped: `--resume` finds it and goes on without waiting. An answer is used
once.

## What the records say

The confirmer's line has `via: "confirm"` and their name as `user`. The run's own line for the step keeps the person
running it as `user` and names the confirmer in `confirmed_by`, so no reader can mistake one for the other. `runs show`
says "confirmed by dana", and the change record's By column names both people. The
[audit log](../reference/audit-log.md) and [JSON events](../reference/json-events.md) references list the fields.

## Where the other person can be

The run and the confirmer share the history, because that is where the answer goes. So the other person can be only
where they see it:

- **The local state directory** is for terminals of one operating system user. Its folders are private to that user, so
  a second user on the same machine cannot see the run. The waiting message says so while the state is local.
- **A shared store** (`state.s3` in the targets file, see [Working in a team](teams.md#sharing-state-between-machines))
  is for people on their own machines: the confirmer needs the same targets file and the same store.

Who someone is, is the operating system user and groups, as for the rest of the [rules](teams.md): a guard rail
between people who trust each other, not access control. Whoever can write to the history can write a line that says
anything; the run ignores a confirmation by someone the rule does not allow, and says so.

A group rule works across machines. `runs confirm` records, in its line, the groups of the rule that the confirmer is
in on their machine (`groups`), and the run accepts a line whose recorded group satisfies the rule, so the machine that
runs the process need not know the confirmer. A rule that names `users` is still checked by name, and `other` still
compares the person running the process with the confirmer. The recorded groups are the confirmer's own word, like the
`user` beside them: they add nothing a person who can write to the history could not already say. When a run does
ignore a confirmation for a group, its warning says whether the groups of the person could not be read on its machine.

## Other commands

- **A webhook** on the target gets an `awaiting` message when a run starts to wait, with the step, who may confirm
  and what they type. That is how the confirmer hears about it.
- **`rehearse`** stops at once at a handed-off step and reports it as "needs a person", rather than waiting for
  every action every night.
- **`apply`** of an approved plan hands the step off as a run does, with its own `--confirm-wait`. The person who
  approved the plan has answered a different question: they are not the confirmer unless the rule names them.
- **A fleet** (`--targets`): each target's run waits for its own confirmation, so forty targets mean forty
  `runs confirm` commands.
- **A revert** does not hand steps off: a manual undo step is asked of the person who runs the revert, since the
  confirmer could not rebuild its steps.
- Not here yet: more than one confirmer, a time limit for each rule, a way for the author of an action to demand a
  second person without a rule.
