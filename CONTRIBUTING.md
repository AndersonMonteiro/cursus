# Contributing to Cursus

This guide explains how to take a slice of periphery work from an issue to a merged pull request. The README describes what the project builds; the ADRs in `docs/adr/` and the phase plans in `docs/plan/` hold the decisions and names a change follows.

## What is open to contributors

Work is divided into slices, and each slice is marked core or periphery by its `scope:` label. Core covers the loop, policy, identity, and audit, and stays with the maintainer. Periphery covers adapters, checkers, datasets, scorers, documentation, and the second agent, and is open to contributors. Issues labelled `scope:periphery` are the work available, and `good first issue` marks the ones that need the least context.

Contributors work from a fork of the repository and do not hold write access to it.

## Issue before pull request

Every pull request closes an issue. To take an existing issue, comment on it and wait for the maintainer to assign it, so two people do not work on the same slice. To propose work that has no issue, open one with the "Slice" template, which asks for the goal, the files touched, the acceptance criterion, what is out of scope, and what the slice depends on. Start once the maintainer has accepted and labelled it.

Package, table, endpoint, and field names come from the issue, the phase plan, or an ADR. When a change needs a name that none of them decides, propose it in the pull request description, and the maintainer decides it in review.

If implementation shows that the scope, criterion, or dependency of an issue is wrong, say so in a comment on the issue before changing course.

## Branches and commits

Branches are named `<type>/<subject>`, with no phase or issue number, for example `docs/tool-contract-guide` or `feat/http-checker`. The types are `feat`, `fix`, `docs`, `ci`, `test`, `refactor`, and `chore`.

Commit messages and pull request titles follow [Conventional Commits](https://www.conventionalcommits.org/en/v1.0.0/) without a scope, for example `feat: add the regex output checker`. Pull requests are merged by squash, so the title becomes the commit message on `main`.

## The pull request

Fill every section of the pull request template except "Reviewer note": what changes, with `Closes #N` for the issue; the decisions you took that the issue or an ADR did not settle, one line each; the open questions, each with the option you took for now; how you verified the change, including the failure cases you exercised; and the security impact. The maintainer applies the `type:` and `scope:` labels, since a pull request from a fork cannot set them, and pull requests are never attached to a milestone.

Go code is formatted with `gofmt` and passes `go vet`. The CI workflow in `.github/workflows/ci.yml` is the authority on what else must pass: lint, tests with the race detector, static analysis, vulnerability and secrets scanning, and the image scan. To run the tests locally against the services they need:

```sh
cp .env.example .env
make up
make migrate
go test -race -count=1 ./...
```

Comments in code explain decisions a reader could not infer from the code, in one or two lines. All data in the repository is synthetic, and so are the values in tests, fixtures, and examples you add.

## Walkthrough and reviewer note

A contributor's pull request is merged after a walkthrough, held in the pull request conversation. In it you explain the change section by section, and the maintainer asks questions until the change and the reasons for it are understood. The maintainer then writes the reviewer note in the pull request, in their own words: what the change does, why it was done this way, and what they would change. The pull request merges once the note is written.

There is no size limit on a pull request. The walkthrough is what decides whether a change was understood, and when it was not, the next one is smaller.

## Mechanisms and failure tests

A slice that introduces a mechanism carries the `adr-required` label. Its pull request adds a one-page ADR in `docs/adr/`, written from `docs/adr/TEMPLATE.md` and numbered after the last one, before or together with the code. A change that alters what the README or an ADR states updates that document in the same pull request.

Every mechanism comes with a Go test that shows its behaviour under failure: a refused input, a broken dependency, a tampered record, whatever the mechanism defends against. Tests of the happy path alone do not satisfy this.

## License

Cursus is licensed under the [Apache License 2.0](LICENSE). Contributions are accepted under the same license, as section 5 of the license states, and there is nothing to sign: no contributor license agreement and no sign-off line on commits.

## Security and conduct

Report a vulnerability privately as described in [SECURITY.md](SECURITY.md), never in a public issue. Participation in this repository follows the [GitHub Community Guidelines](https://docs.github.com/en/site-policy/github-terms/github-community-guidelines).
