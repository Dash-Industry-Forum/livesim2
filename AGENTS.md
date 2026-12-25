# AGENTS.md

Read [CONTRIBUTING.md](CONTRIBUTING.md) first. It has the build and test commands, an overview of the
code, the code conventions, the commit message rules, how to add changelog entries and how releases
are prepared. In addition:

- Activate the virtual environment before committing, `source venv/bin/activate`, so that the
  pre-commit hooks find their tools.
- Stage changes with `git add -u`, and new files by their path. Never use `git add .` or `git add -A`,
  since checkouts often hold untracked test content.
- Only commit messages and pull request descriptions tell history: what was broken, why it changed,
  and measurements. Code comments, test comments and changelog entries describe the current behaviour.
