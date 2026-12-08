# chronicle

Turns AI-assisted tinkering into blog drafts, without bookkeeping.

chronicle reads the sessions of the AI assistants on a machine (Antigravity `agy`, Claude Code, OpenCode, Zed agent threads, plus zsh history and exported cloud chats), deduplicates sessions synced across providers by `agentsync`, archives them, groups them into **efforts** with a local model, keeps private effort notes, and drafts blog posts as pull requests in the writer's voice. When it can't decide something, it asks (a **nudge**), through a desktop notification and any coding agent.

Built for one person's setup ([tinkering](https://github.com/mirza-src/tinkering) blog, NixOS, llama-swap); the spec is [`specs/chronicle.md`](https://github.com/mirza-src/tinkering/blob/main/specs/chronicle.md) in the blog repo.

## How it works

1. **Ingest**: adapters in `internal/source` convert each assistant's store into one session format; everything lands in a local SQLite archive (`~/.local/share/chronicle`), never in git or the cloud.
2. **Classify**: by the repository a session ran in. Public repos, own private repos and directories outside repos are *full detail*; private repos of organisations are *findings only*; unknown visibility asks. Directories that have since moved are found again under `~/src` or `~`.
3. **Group**: once a session has been quiet for 30 minutes (newest first), the local model names each separate goal in it, without seeing the existing efforts, then matches each goal against the efforts with one narrow "same goal?" question. Factual notes (tried, commands, errors, outcome) go to the local notes repo, one commit per session. A resumed session only contributes what is new.
4. **Findings**: findings-only sessions are read only by the local model, which extracts general lessons with invented examples, each rated 1-5. Anything naming the private work, duplicates and low-rated ones are set aside; the rest wait for approval in one batched question a day.
5. **Drafts**: a finished effort (or approved finding) is drafted by the headless coding agent (`agy` by default, or `claude`) with the Voice Guide, scanned for secrets and private names, and opened as a pull request. At most 10 open at once; manual drafts ignore the cap.
6. **Previews**: every open draft PR is built with Quartz into a preview site (served by a web server of your choice; on legion, tailnet-only) and the link is commented on the PR.
7. **Refresh**: open draft PRs written under older drafting rules (`DraftSpec`) or aimed at another branch are rebuilt on the current branch and, unless you edited them, revised.
8. **Voice**: after a post is merged, the difference between first draft and published post becomes a proposed Voice Guide change.

Local-model work runs at idle priority and waits while another model or a game holds the GPU.

## Dependencies

chronicle is one static Go binary. Git (go-git), GitHub (go-github, with the token `gh` keeps in the system keyring, or `GH_TOKEN`), desktop notifications (D-Bus) and GPU checks (NVML, loaded at run time) are libraries. It starts only two programs: `agy` (or `claude`) to draft, and `npm`/`npx` for Quartz previews (optional).

## Use

```
chronicle status                 what it is doing: efforts, drafts, previews, questions
chronicle nudges                 answer open questions
chronicle draft <slug>           draft a post now
chronicle interview <slug>       edit a draft through an interview with the configured agent
chronicle brief <slug>           the interview brief, for any agent
chronicle push <slug>            push edits made in a draft's working copy
chronicle refresh <slug>|--all   rebuild open draft PRs under the current rules
chronicle redraft <slug>         write an open draft again from its notes
chronicle preview <slug>         rebuild a draft's preview now
chronicle regroup --yes          discard efforts and group all sessions again
chronicle mcp                    MCP server for agents (same actions)
```

## Install (Home Manager)

```nix
inputs.chronicle.url = "github:mirza-src/chronicle";
# ...
imports = [ inputs.chronicle.homeManagerModules.default ];
programs.chronicle = {
  enable = true;              # CLI, config, MCP + skill for agy, Claude Code, OpenCode, Zed
  collector.enable = true;
  collector.host = "legion";  # the one machine that owns the archive
  settings = {
    maxOpenDrafts = 10;
    previewDir = "/var/lib/blog-preview";   # optional
    previewURL = "https://legion.example.ts.net/blog-preview";
  };
};
```
