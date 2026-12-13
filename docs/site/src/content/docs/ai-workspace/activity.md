---
title: Agent activity
head:
  - tag: title
    content: "AI agent activity and usage | Anorak"
description: See where agent time goes in a repository or across the whole site, how it's counted, and who can see it.
---

Anorak keeps how long every agent turn ran and what it was for, and turns that into graphs: how many hours went to
planning, building, reviews and fixes, how much of each day agents were working, and how many pull requests got merged.

## Where to find it

- **A repository**: open its **Activity** tab, then **Agents** in the left menu, after Recent Commits.
- **The whole site**: site admins open **Site Administration → Monitoring → Agent activity**. It shows the same graphs
  for every repository at once, plus a table with a row per repository. Each repository's name opens its own Agents page.

Both show the last 7 days. Pick **30 days** or **90 days** above the first graph; on 90 days each bar is one week,
starting on Monday. The choice stays in the address, so a link shares the same view. Days follow your browser's time
zone, so a teammate in another zone sees the same link in theirs.

## What the page shows

- **Agent hours**, **went to fixing after review**, **agents working** (hours a day) and **pull requests merged**: the
  tiles across the top.
- **Agent hours by phase**: a bar per day, split into the five phases below. Hover or focus a bar for its numbers.
- **Hours of the day agents were working**: the time at least one agent was running, out of 24.
- **Pull requests merged**: by agents and by people.
- **Tasks that took the most time** (repository page): the five tasks with the most agent hours, where their time went,
  how many reviews they had and their pull request. Each opens its task.
- **By repository** (site page): every repository with agent time, most first.

With no agent work in the chosen range the page says so and offers 90 days instead.

## How it's counted

| | |
| --- | --- |
| Planning | Turns in Plan mode. |
| First build | Work turns before the task's first review. |
| Review | Review turns: the reviewer model reading the change. |
| Fixing after review | Fix turns, plus any Work turn after the task's first review (follow-up asks, CI fixes). |
| Pipeline steps | Agent steps that pipelines ran. |
| How long a turn ran | From the moment the turn was queued until it finished, failed or was stopped. Waiting for an agent host to pick it up counts, and so does the gap when a host drops out and the same turn is picked up again. Time waiting for someone to answer an approval card or a question is left out. A turn still running counts up to now. |
| Agent hours | How long each turn ran, added up. Two agents working at once count twice, so a busy day can go past 24 hours. |
| Hours of the day agents were working | Clock time with at least one turn running. Two agents at once count once. |
| Pull requests merged | Every pull request merged into the repository, once, on the day it merged. **By agents** means it came from an agent task's branch (also when someone opened it from there by hand, as the task shows it as its pull request), a pipeline step opened it, or a task's change to a linked CI repository did. The rest are by people. |
| Tasks | Tasks with agent time in the chosen range. |
| Days | In your time zone. Today counts up to now and is left out of the a-day averages. |

Turns from before Anorak kept their times aren't counted.

## Who can see what

- The repository page shows to anyone who can see the repository's agent tasks: read access to its code while agents
  are on, the same rule as for its tasks.
- It counts only the tasks you could open. Pipeline steps need access to the repository's pipelines (Actions), and
  pipeline tasks hidden from task lists never show up in the task table, though their time counts for those who can see
  pipelines. Pull request numbers need access to the repository's pull requests.
- The task table shows a task's title, time, reviews and pull request, never its chat.
- The site page is for site admins only and counts everything.
