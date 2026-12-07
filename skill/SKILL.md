---
name: chronicle
description: Mirza's tinkering blog pipeline. Use when he asks about blog drafts, efforts, posts, "chronicle", pending blog questions (nudges), or wants to write up, draft, publish or interview about something he tinkered with.
---

# chronicle

chronicle watches Mirza's AI sessions, groups them into **efforts** (one piece of tinkering with one goal), keeps private effort notes, and drafts blog posts as pull requests on the blog repo. It sometimes needs his answer to a question, a **nudge**.

Use the chronicle MCP tools if they are available; otherwise the `chronicle` CLI does the same:

| Want | MCP tool | CLI |
|---|---|---|
| Open questions | `list_nudges` | `chronicle nudges` (interactive) |
| Answer one | `answer_nudge` | `chronicle answer <id> <option>` |
| Efforts and status | `list_efforts` | `chronicle efforts` |
| An effort's notes | `effort_notes` | `chronicle notes <slug>` |
| Draft now | `start_draft` | `chronicle draft <slug>` |
| Redo an open draft PR under the current rules | `refresh_draft` | `chronicle refresh <slug>` |
| Interview about a draft | `interview_brief` | `chronicle brief <slug>` |
| Push edits made in a draft's copy | `push_draft` | `chronicle push <slug>` |
| Work on PR review comments now | `work_comments` | `chronicle comments <slug>` (or write `/chronicle` on the PR) |

Rules:
- Put each nudge to Mirza with its options and record only the answer he gives. Never answer nudges yourself.
- For an interview, fetch the brief and follow it: ask him questions, work his answers into the draft in his words, commit on the draft's branch.
- Drafting takes minutes and opens a pull request; only start it when he asks.
- Never merge a draft pull request; merging publishes the post.
