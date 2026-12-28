---
title: Usage
head:
  - tag: title
    content: "AI plan limits and token usage | Anorak"
description: How much is left of your Claude and Codex plans, when each limit resets, the tokens Anorak's tasks used, and where the numbers come from.
---

The **usage button** at the bottom of the [task list](/ai-workspace/#the-task-list), left of **Customize**, shows how
much is left of each AI plan you are signed in to. A click opens the **Usage** popup with two tabs: **Limits**, every
limit window the engines report, and **Tokens**, what Anorak's tasks used. The popup always opens on Limits.

![The task list's footer with the usage button open above it: the Limits and Tokens tabs with Limits picked; a Claude card on two agent hosts with its weekly limit and its weekly limit for one model, each with a bar, a pace mark, the percent left, when it resets and Under pace; a Codex card with its 5-hour session and weekly limit; a Gemini CLI card with no plan limits and its tokens for the last 7 days; and Checked 2 min ago with the All usage link at the bottom](../../../assets/usage-popup.png)

## The button

| What it shows | When |
| --- | --- |
| A small grey bar per engine | Every engine has 20% or more left of its tightest limit. Each bar is what is left. |
| The lowest engine in amber, with words such as **Claude 12% left** | An engine has less than 20% left of a limit. |
| The engine in red, with the wait, such as **Claude back in 2h 10m** | An engine is at a limit and refuses work until it resets. |
| **Usage** | No engine you are signed in to reports plan limits. |

A limit of one model, such as Claude's weekly limit for Fable, counts too, and the words name it: **Claude · Fable 12%
left**. The engine's other models still run.

When the words need the room, **Customize** shrinks to its icon. The button updates by itself as the task list does,
and again when a limit resets: no reload needed.

## Before you send

When the engine picked in a prompt box, on Home, a repository's **New task** or a task's reply box, has less than
10% left of one of its limits, a line under the box says so: **Claude has 8% of its weekly limit left, back to full in
1d 19h.** When it is at a limit, the line says so instead, with when that limit resets when the engine reported it.

![Home's prompt box with Go backend, a Claude agent, picked; under it, in amber, Claude has 8% of its weekly limit left, back to full in 1d 19h, and a Use Codex link](../../../assets/usage-line.png)

- A limit of one model, such as Claude's weekly limit for Fable, counts only when the box sends with that model: an
  agent on Fable, or on the engine's default model while that is Fable. **Claude has 5% of its weekly limit for Fable
  left** shows for an agent on Fable, and not for one on Opus.
- **Use Codex** (or another engine) shows when you're signed in to an engine known to have more left that isn't at a
  limit. It picks that engine in the box for you, as picking it yourself would; in a task's reply box that changes
  the engine for the task's next messages.
- Sending still works without it: the line only warns.
- The line goes away by itself when you pick another engine or the limit resets, no reload needed. A limit whose
  reset time passed since the engine's last report never shows as low.

## The Limits tab

The popup opens upward over the task list. On a phone it is a sheet from the bottom of the screen. **Esc**, a click
outside it or **×** closes it.

- **One card per sign-in.** Two agent hosts reporting the same engine with matching limits (the same reset times and
  within 2 percent) share a card that says **on 2 hosts**; hover it for their names. That only says they look the same,
  not that they share an account. Otherwise each host has its own card, named after the host.
- **Each limit window** the engine reports: Claude's weekly limit and, beside it, a weekly limit per model when the
  plan has one, such as **Weekly · Fable**; Codex's 5-hour session and weekly limit. Each has a bar of what is left, the percent left, and when it resets.
- **The pace mark** on each bar is where you would be if you used the window evenly up to now. **Under pace** means you
  have more left than that, **On pace** within 5 points of it, and **Ahead of pace** (amber) less.
- **Reset since the last check**: a window whose reset time passed after the engine last reported it shows no percent
  until the next report. Anorak doesn't guess that it is back to full.
- **Engines without plan limits**, such as Gemini CLI, OpenCode, Antigravity, a model server or an API key, show the
  tokens Anorak's tasks used on them in the last 7 days instead: today and the 6 days before, by the days of your
  browser's time zone.
- **Checked N min ago** at the bottom is how old the oldest report shown is; every other number is at least that
  fresh.

## The Tokens tab

![The Tokens tab: 4.8M tokens in the last 7 days with the Today, 7d and 30d buttons; one bar per day, each split into Claude, Codex and on one day Gemini CLI; the engines' totals; By engine with Claude's and Codex's models, their cached share and Codex's sub-agents row; and the top 3 tasks](../../../assets/usage-tokens.png)

- **Today, 7d or 30d.** The total at the top is every token Anorak's tasks used in that range: today, today and the
  6 days before, or today and the 29 days before, by the days of your browser's time zone. The tab opens on 7d.
- **One bar per day**, split by engine, the tallest day filling the chart; Today has a single day, so it shows no
  bars. Hover a bar, tap it, or move through the days with the arrow keys, and the line under the chart shows that
  day's tokens per engine instead of the range's totals; **Esc** puts the totals back.
- **By engine** lists each engine and model, with how much was read from the engine's cache (cached tokens cost a
  plan far less). Codex counts its sub-agents apart from its turns, so they have their own **sub-agents** row under the
  model whose turns started them; Claude's turns already include theirs.
- **Top tasks** are the three tasks that used the most; a click opens the task. A task that was deleted, or that you
  can no longer see, still counts, as **A deleted or hidden task** without a name or link.
- Numbers being read again after a while (a range you looked at before, or the page shown again later) show dimmed
  with **Refreshing…**; if a read fails, they say how old they are. Numbers from before midnight never show as
  today's.

## The All usage page

**All usage**, at the bottom of the popup, opens **Settings → AI → Usage**: the Limits cards side by side and the
Tokens view at full width, opening on 30 days, with all 10 top tasks. It refreshes itself every minute; no reload
needed.

![The All usage page in settings: the Limits section with the Claude, Codex and Gemini CLI cards side by side and Checked 2 min ago; the Tokens section with the last 30 days, one bar per day, the engines' totals, and By engine beside all the top tasks, one of them a deleted or hidden task](../../../assets/usage-page.png)

## Where the numbers come from

The limits come from each engine's own program on the agent host, running as you, the same way it reports them to
you in a terminal. Anorak never signs in to a provider's website or calls its API with your sign-in, and keeps no
credential for it. It keeps only the latest report of each window: its name, the percent used, its length, its reset
time and when it was read, never an account name or address.

| Engine | Reports plan limits | How often |
| --- | --- | --- |
| Claude Code, signed in on a plan | yes | during its turns, when the agent host starts and every 10 minutes, from its `/usage` (which uses none of the plan), so a model's own limit such as Fable's shows before any task ran on it |
| Codex, signed in on a plan | yes | when the agent host starts, after each Codex turn and every 10 minutes |
| Gemini CLI, OpenCode, Antigravity, model servers, API keys | no | shows its token count instead |

The tokens are what the engines report for each finished turn of an Anorak task (input, output and cache reads),
counted for the person whose sign-in ran the turn. Use of the same plan outside Anorak, such as in your own terminal,
isn't in them, though it does count against the plan's limits above. A turn whose engine reported no tokens counts as
none.

You see only your own usage: the sign-ins on the agent hosts that run your tasks.

## For agents and scripts

The same numbers are in the REST API, for the signed-in person only (the API reference at `/api/swagger` on your
Anorak describes every field):

- `GET /api/v1/user/agents/usage/limits`: every limit card, with its hosts and windows.
- `GET /api/v1/user/agents/usage/tokens?range=today|7d|30d&tz=<IANA time zone>`: tokens by day, engine and model, and
  the top tasks.
