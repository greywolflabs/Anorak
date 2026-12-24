---
title: Sub-agents
head:
  - tag: title
    content: "AI sub-agents in a task | Anorak"
description: The helpers an agent starts during a turn, where a task shows them, what Anorak keeps of each, and how their approvals work.
---

During a turn an agent can start **sub-agents** of its own: helpers that read, search and check things for it, often
several at once. This page covers where a task shows them, what Anorak keeps of each one, and how they ask you before
running something.

## Which engines report them

- **Claude Code** reports every sub-agent its Agent tool starts, and the ones those start in turn.
- **Codex** reports the agents it spawns. Codex 0.153.0 and newer don't tell Anorak what they asked a sub-agent, so
  for those **What it was asked** says so instead, and the sub-agent is named after Codex's short name for its task.
- **OpenCode, Gemini CLI and Antigravity** don't report sub-agents. Their tasks list only the task's own agents.

Tasks from before Anorak recorded sub-agents don't list theirs either: their steps read as one list, as they always did.

## The Agents card

The **Agents** card beside the chat says who worked on the task. Folded, its line says **2 working** with a blue dot
while sub-agents run, else how many agents and sub-agents the task used. Click it to open it; the page remembers
whether it is open.

- **Working now**: the sub-agents running right now, in the order they started, with their kind, how many steps
  they took so far and how long they have been running.
- **This task's agents**: the agents that ran the task's turns, with what they did here (**coding**, **reviewer**,
  or **node** for a [pipeline](/pipelines/) node's turn), how many turns and how long they worked, and for a reviewer
  how many reviews it gave and its last answer. On the right, when it last worked.
- **Previous sub-agents**: the finished ones, by the turn that started them, newest first. A green dot is done, red
  failed or denied, grey means its turn ended before it answered, or, with **in the background**, that it runs in
  the background on an engine that doesn't say when it finishes, so Anorak saw it start and nothing more. The first 20 show; **Show all** loads the rest.

A sub-agent that another sub-agent started sits a step in under it. Click a sub-agent to
[open it](#a-sub-agent-opened). A task whose agents started none says **No sub-agents in this task.**

![The Agents card on a task whose agent started two sub-agents, one of them still working](../../../assets/agents-card.png)

## In the chat

While a turn runs, its steps fold into a **Worked** line you can open. Each sub-agent is one row there, folded to
start: its name, whether it runs (blue dot), is done (✓) or failed (✗), how long it worked and how many steps it took,
and while it runs its latest step. Click the row to see:

- **Asked**: what the agent asked it to do.
- **Did**: its first five steps. **… more steps** shows the rest, and a click on a step its input and output. A
  sub-agent that this one started is a row among them.
- **Answered**: the first lines of what it told the agent.

**Open** shows [the whole sub-agent](#a-sub-agent-opened) next to the chat.

A sub-agent's own steps count in its row, not in the turn's: the **Worked** line counts sub-agents by themselves
("2 reads · 2 sub-agents"), and the line under the chat says how many are running. A grey dot and "no answer: its turn
ended" mean the turn stopped before the sub-agent answered; a grey dot and "in the background" mean the engine started
it in the background and doesn't say when it finishes, so the row has no time and no answer.

![A turn's work with two sub-agents: one opened, showing what it was asked, its steps and its answer, and one still working](../../../assets/chat-sub-agents.png)

## A sub-agent opened

Click a sub-agent in the Agents card, **Open** in its row in the chat, or its name on an approval, and the side panel
widens to show it next to the conversation:

- **Its facts**: whether it runs, is done or failed, its kind, the engine and model, how long it worked, its steps and
  tokens, and which agent started it in which turn. For one that another sub-agent started, click **Started by
  sub-agent …** to open that one. Point at a number to see whether the engine reported it. What Anorak doesn't know is
  left out.
- **What it was asked**: the whole text, with a copy button.
- **What it did**: its steps. Click a step for its input and output, and a sub-agent it started to open that one.
- **What it answered**: the whole answer. For one in the background on an engine that doesn't say when it finishes,
  a line says so instead.

While it works, its steps, time and answer come in by themselves. You can only read here: to stop it, stop the turn.

**Show in chat** takes the chat to the sub-agent's row. **×** or `Esc` closes it and gives the panel its width back.
The page's address names the open sub-agent, so a reload, the browser's Back button and a link you share all work. On a
narrow window or a phone it takes the whole screen.

![A finished sub-agent opened next to the chat: its facts, what it was asked, what it answered and its steps](../../../assets/sub-agent-open.png)

## When a sub-agent asks

A sub-agent asks before running a tool that needs your say, as the main agent does, and the task shows **Needs you**.
The card in the chat says **Asked by sub-agent** and its name under its title; click the name to open it. Once you
answer, the answer sits on that step inside the sub-agent's row, and says which sub-agent asked too.

![The agent's sub-agent Check the tests asking to run pnpm test, with Allow once, Always for this task, Allow all tools and Deny](../../../assets/sub-agent-approval.png)

The answers are the same as for the main agent (see [Answer the agent](/ai-workspace/#answer-the-agent)), and so is
what they cover: **Allow once** and **Deny** are for that one call, while **Always for this task** and **Allow all
tools** count for the rest of the task, for the agent and all its sub-agents alike. A card that only offers **Allow
once** and **Deny**, such as a change to the repository's pipelines, does the same for a sub-agent.

## In the task lists

A task whose sub-agents are working shows how many on its row, such as **2 sub-agents**, in the task list on the left
and on a repository's **All tasks** page, and nothing shows when none runs. On your own tasks, the ones you
started or drive and those in your repositories, it comes and goes as they start and finish, without a reload, and so
does the row of the task you have open. Other lists catch up within a minute.

![A working task in the task list saying 2 sub-agents](../../../assets/sub-agents-list.png)

## What Anorak keeps

For each sub-agent Anorak keeps what it was asked, every step it took and its answer, as part of the task. What a
sub-agent says between its steps, and its thinking, aren't kept. A turn too large for Anorak's limits keeps its
sub-agents but may leave out their names and texts; then the row says **Sub-agent** and the opened view says what was
left out.

## How a turn ends

The turn goes on until its sub-agents are done, also when the agent itself has finished, so their answers aren't lost.
**Stop** stops the whole turn, its sub-agents with it: a sub-agent can't be stopped or messaged by itself.
