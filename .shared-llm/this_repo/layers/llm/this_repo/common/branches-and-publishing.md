## Branches and publishing

- **A push to `main` publishes public images** to Docker Hub, through the GitHub Action. Ask the owner before each merge to `main`.
- Never run `task push`, and never push an image from a computer.
- Work on a branch, in its own worktree. Open a pull request into the feature branch that the owner named, or into `main` when there is none.
- A change of `grub.cfg` or of the memory OS spans `ec2-memory-os` and this repository. Build `ec2-memory-os` locally for the tests, and merge the two one right after the other.
- **This repository is public.** No token, AWS account id, credential path, private host name or personal detail in a commit, a pull request, a doc or these instruction files.
  A brief or the owner says where credentials are.

## These instruction files

`AGENTS.md` and `CLAUDE.md` are generated and committed, so that every worktree has them. Never edit them by hand. Edit the layers in `.shared-llm/this_repo/`, then run `just update` in the
`llm-config-setup` kit. `.shared-llm/public/`, `.claude/` and `.pi-skills/` are generated too and are not committed.
