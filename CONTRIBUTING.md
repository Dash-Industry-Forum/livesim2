# How to contribute

The `livesim2` project serves as the reference live streaming source for the DASH Industry Forum, other fora and
and other parties.

As an open source project, livesim2 operates under under a [meritocratic governance model](https://github.com/Dash-Industry-Forum/dash.js/wiki/governance-model) as dash.js, and we welcome contributions of any kind. Naturally this includes software contributions, but we also welcome help on documentation, testing, project coordination, marketing, release preparatioand more.

## Submitting and managing Issues

We track work in our [Issue tracker](https://github.com/Dash-Industry-Forum/livesim2/issues) and welcome anyone to add items that we should consider. Tracked issues include, but are not limited to, bug reports, feature requests and documentation (support) requests.

To add an issue simply visit the issue tracker and click the "New Issue" button. However, before adding an issue please search to see if there is an existing issue and consider adding more information to that entry rather than creating a new one.

Once an issue has been submitted it will be examined by a member of the developer team and labeled to indicate the likelihood of the issue being addressed in the near future. This is done by assigning a priority labels of either "Pri-Critical", "Pri-High", "Pri-Medium" or "Pri-Low". The meaning of each of these labels is described below. Occasionally an issue will be marked as "wontfix". These issues are invalid in some way, for example, they may be a duplicate of an existing issue, they may not be reproducable or they may not relevant to this project. When an issue is marked as "wontfix" the developer should indicate why this is the case in a comment on the issue.

### Pri-Critical Issues

These are issues that are considered critical to the current development plans and will be included in the next milestone. These issues should also be assigned to a milestone to indicate when they will be delivered.

It is likely that a developer is already working on, or planning to work on, this issue as part of their existing commitments. Anyone wishing to contribute to a critical issue ought to post a message to the project mailing list or issue tracker to ensure their work will be aligned with ongoing work by other developers.

### Pri-High Issues

High priority issues are ones that affect the current development plans and are intended to be in the next release. As with critical issues these should be assigned to a specific milestone, however, it is possible that these issues will slip to a later milestone.

Contributors wishing to work on these issues are well advised to indicate that they plan to work on them in order to ensure they are not duplicating ongoing or planned work by other contributors. By picking up one of these items you ensure that it will be included in the next release.

### Pri-Medium Issues

Medium priority issues do not affect the development plans for the next release but are expected to become important in future releases. These issues may be assigned to a milestone to indicate when they are likely to be fixed. However, the only way to ensure this is the case is to contribute fixes for these issues.

### Pri-Low Issues

Low priority issues are considered valid issues that users might see. However, they are not currently considered important by the current developers. These issues are unlikely to be fixed in the foreseeable future and thus will not be assigned to a milestone.

If you find a low priority issues is affecting your use case then the only way to ensure it gets addressed is to contribute a fix yourself (or have someone else create a fix on your behalf).

## Process for contributing code

1. Before starting work on a new feature, enhancement or fix, ask the group if anyone else is already working on the same task. This will avoid duplication of effort.
2. Read and understand the wiki sections on [Developer Getting Started Guide](https://github.com/Dash-Industry-Forum/livesim2/wiki/Developer-Getting-Started-Guide).
3. Fork the repository and setup a new branch to work in.
4. In each of your files, include the required header BSD-3 header available [here](https://github.com/Dash-Industry-Forum/livesim2/wiki/resources/source_header.txt)
5. Add or modify unit tests for any new or modified functionality in your patch.
   Tests which use a full URL like the tests in `handler_livesim_test.go` are
   preferrable.
6. Check the test coverage by running "make coverage" and make sure that it does not decrease.
7. Update the matrix of functionality provided in `livesim2/app/static`
8. If you are submitting code as an individual or on behalf of a company who is _not a member_ of the DASH [Industry Forum](http://dashif.org/members), then download, sign, scan and email back to the email list the [Feedback Agreement](https://dashif.org/docs/DASH-IF-Feedback-Agreement-3-7-2014.pdf).
**NOTE! This needs an update** Your code will not be reviewed and accepted by the Admins until this has been received. DASH IF members do not need to take this step, as the Forum's By-Laws already cover your submission to this open source project.
9. Issue a Pull Request.
10. The Admins will review your code and may optionally request conformance, functional or other changes. Work with them to resolve any issues.
11. Upon acceptance, your code will be added to the main branch and available for all.

Coding agents follow these conventions too, with the additions in [AGENTS.md](AGENTS.md).

## Setting up

The Go version needed is the one in [go.mod](go.mod). Build, test and lint with

    make build
    make test
    make check

The binaries end up in `out`. `make check` needs [golangci-lint](https://golangci-lint.run) v2.

Pre-commit hooks run `go fmt`, `golangci-lint` and the unit tests, and check that the generated
`*_templ.go` files are up to date. Install them once per clone with

    make pre-commit-install

which creates a Python virtual environment in `venv` with `pre-commit` and installs the hook.

## Overview of the code

There are three applications, each with its logic in an `app` package:

- `cmd/livesim2`: the live source simulator, which serves VoD DASH assets as synchronized live streams
- `cmd/dashfetcher`: downloads DASH VoD assets
- `cmd/cmaf-ingest-receiver`: receives CMAF live ingest

`livesim2` scans its `vodroot` directory for VoD assets at startup (`asset.go`) and keeps the timing of
their segments. The options in the URL of a request are parsed into a `ResponseConfig` (`configurl.go`),
and the MPD (`livempd.go`) and the segments (`livesegment.go`) are then generated for the current time.
The query parameter `nowMS` sets another time, which the tests use.

Code that does not depend on the server is in `pkg`, for example `pkg/drm` (CPIX and encryption),
`pkg/scte35` and `pkg/patch` (MPD patches). The main external modules are
[mp4ff](https://github.com/Eyevinn/mp4ff) for MP4 boxes and
[dash-mpd](https://github.com/Eyevinn/dash-mpd) for MPDs.

## Code conventions

- Run `go fix -diff ./...` on new code. It should not suggest any changes.
- Never edit a `*_templ.go` file. Change the `.templ` file, run `make templ`, and commit both.
- A new URL option also needs its place in the README or the
  [wiki](https://github.com/Dash-Industry-Forum/livesim2/wiki), in `cmd/livesim2/app/static/features.html`,
  and, if users should find it there, on the `/urlgen` page (`handler_urlgen.go` and `urlgen.templ`).
- Code comments describe the current behaviour. What was broken before and why it changed belongs in
  the commit message and the pull request description.

## Commit messages

Commit messages follow the [Conventional Commits](https://www.conventionalcommits.org/) specification,
for example

- `feat(sgai): add startwithoffset=<0|1> to sgai_`
- `fix(cmaf-ingest-receiver): correct the sizes in sidx when boxes grow`
- `chore(deps): use Go 1.27.5`

## Changelog

Each change that users will notice adds an entry to the `[Unreleased]` section of
[CHANGELOG.md](CHANGELOG.md), under one of the [Keep a Changelog](https://keepachangelog.com/en/1.0.0/)
headings such as Added, Changed, Fixed and Removed. Keep each entry to one or two lines that say what
changed for users and name the affected option, API or tool. Changes that users don't notice, such as
tests, CI and refactoring, need no entry.

## Releases

The version is not in the code: `internal.Version()` reads what Go embeds from the git tag and commit.
Maintainers release version X.Y.Z like this:

1. On a branch `release/vX.Y.Z`, change only CHANGELOG.md, in a commit `chore(release): vX.Y.Z`:
   - move the `[Unreleased]` entries to a new section `## [X.Y.Z] - YYYY-MM-DD`;
   - reset `[Unreleased]` to "- Nothing yet";
   - update the compare links at the end: `[Unreleased]` compares from `vX.Y.Z`, and `[X.Y.Z]` is new.
2. Open a pull request and merge it. Other changes that the release needs go in pull requests of their
   own before it.
3. Tag the merge commit and push the tag, `git tag vX.Y.Z && git push origin vX.Y.Z`. That builds and
   publishes the Docker image, whose `/version` then reports `vX.Y.Z`.
