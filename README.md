# chronicle

Turns AI-assisted tinkering into blog drafts, without bookkeeping.

chronicle reads the sessions of the AI assistants on a machine (Claude Code, OpenCode, Zed agent threads, plus zsh history and exported cloud chats), archives them, groups them into **efforts** with a local model, keeps private effort notes, and drafts blog posts as pull requests in the writer's voice. When it can't decide something, it asks (a **nudge**), through a desktop notification and any coding agent.

Built for one person's setup ([tinkering](https://github.com/mirza-src/tinkering) blog, NixOS, llama-swap); the spec is [`specs/chronicle.md`](https://github.com/mirza-src/tinkering/blob/main/specs/chronicle.md) in the blog repo.

## How it works

1. **Ingest**: adapters in `internal/source` convert each assistant's store into one session format; everything lands in a local SQLite archive (`~/.local/share/chronicle`), never in git or the cloud.
2. **Classify**: by the repository a session ran in. Public repos, own private repos and directories outside repos are *full detail*; private repos of organisations are *findings only*; unknown visibility asks.
3. **Notes**: once a session has been quiet for 30 minutes, the local model assigns it to efforts and appends factual notes (tried, commands, errors, outcome) to the private notes repo, one commit per session.
4. **Findings**: findings-only sessions are read only by the local model, which extracts general lessons with invented examples; anything naming the private work is dropped, and each finding needs approval.
5. **Drafts**: a finished effort (or approved finding) is drafted by headless Claude Code with the Voice Guide, scanned for secrets and private names, and opened as a pull request. At most 10 open at once; manual drafts ignore the cap.
6. **Voice**: after a post is merged, the difference between first draft and published post becomes a proposed Voice Guide change.

Local-model work runs at idle priority and waits while another model or a game holds the GPU.

## Use

```
chronicle nudges            answer open questions
chronicle efforts           list efforts
chronicle draft <slug>      draft a post now
chronicle interview <slug>  edit a draft through an interview
chronicle mcp               MCP server for agents
```

## Install (Home Manager)

```nix
inputs.chronicle.url = "github:mirza-src/chronicle";
# ...
imports = [ inputs.chronicle.homeManagerModules.default ];
programs.chronicle = {
  enable = true;              # CLI, config, MCP + skill for Claude Code, OpenCode, Zed
  collector.enable = true;
  collector.host = "legion";  # the one machine that owns the archive
  settings.maxOpenDrafts = 10;
};
```
