# Checklist

Before a process goes into use:

- [ ] Every check changes nothing, and reports done only when the whole effect is in place.
- [ ] Every apply that can fail halfway builds its result somewhere else and moves it into
      place last.
- [ ] A check that finds its step done sets the step's outputs.
- [ ] Parameters declare what they take, with `Type`, `Choices` and `Validate`; checks that
      need the outside world are a first step. `Build` only puts the steps together: it
      rejects nothing and has no side effects.
- [ ] No secret is in code, `Config`, a parameter, an output or a command line: only
      references, resolved in steps.
- [ ] Values reach SQL as bind parameters or through `Ident` and `Literal`, remote commands
      through `Quote`, and request bodies through an encoder.
- [ ] Every manual step has a `Done`, if there is any way to check the work.
- [ ] A step that can hang, such as one over the network, has a `Timeout`; one that a blip can
      fail has a few `Attempts`, and a check that sees its whole effect.
- [ ] Anything that changes production is behind a gate, or a target with `"confirm": true`.
- [ ] What differs between environments, such as hosts and secret references, comes from
      targets, not from flags typed each time.
- [ ] `Version` changed if steps kept their names but changed what they do.
- [ ] Tests run each step's check both ways, with fakes or in a temporary directory.
- [ ] Steps of your own say what they do with a `Doc`, a step whose reason isn't obvious
      has a `Purpose`, and actions have `Examples`.
- [ ] `DOCS.md` is regenerated, and its test passes.
- [ ] `--dry-run` was run against the real target, and the plan is what you expect.
