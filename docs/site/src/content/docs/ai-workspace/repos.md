---
title: Tasks across repos
head:
  - tag: title
    content: "AI agent tasks that change several repositories | Anorak"
description: One task that changes several repositories, with a branch and a pull request in each and one button that merges them in order.
---

A change can span several repositories: an API in `orders`, the code that uses it in `billing-ledger` and `web`.
Instead of three tasks and a merge order you keep in your head, one task can change all of them. It keeps one
conversation, gets a branch and a pull request in each repository, and has one button that merges them in order.

The repository you start the task in is its **home**. The conversation, the task's number and page, who can read it
and what the agent remembers stay there. The other repositories are **added repos**, at most 9.

## Add repos when you start

In the prompt box on Home, **+ Add repo** beside the repository chip opens a list of repositories you can push to:

- **Repos this task changes** lists those you already picked, with ✓.
- **Add** lists the others that match what you type, those you can add first. One you can't add is greyed out, with
  why: for example "you can't push here", "agents are off here", or "orders isn't private, so this task can't include a
  private repo".
- **more private** marks a repository some people who see the home repository can't see.

Each repository you pick becomes a chip, with **×** to drop it. Each starts from its own default branch; the branch
chip applies to the home repository. Picking another home repository drops the picks.

Two kinds of repositories get a line under the box before you start:

- **More private than home** (amber): "billing-ledger is more private than orders. People who can see orders but not
  billing-ledger will still see what the agent writes about it in this task." The task's readers also see the added
  repository's name. **Remove it** drops it.
- **More open than home** (purple): people who can see that repository can't see home, so its branch and pull request
  don't use home's name or the task's title. They get a plain name, shown before anything is made, such as branch
  `task/17-add-refunds` and pull request `17-add-refunds`: the linked issue's number (else the task's number), then a
  short name from the task's title. **Edit** changes the short name. If another task takes that name before you start,
  the box says the name changed, so check the new one and start again.

A private repository can't join a task whose home repository is public or open to signed-in users.

## Add a repo later

The task's driver can add a repository while the task runs: **⋯** on the Branch card, or on the Repos card, then
**Add repo** opens the same list and lines. A repository added while the agent works reaches it on its next turn.

The agent can ask for a repository too. It asks on a card in the chat, **Allow once** or **Deny**, and nothing is
added without your click. The card shows the same warnings. **Edit name** on it denies the card and adds a line to
your message, so the agent asks again with the name you want.

**⋯** on the Repos card also holds **Remove from task** for an added repository that has no pull request yet.

## The Repos card

On the task page, a task with added repos shows the **Repos** card where the Branch card was. It has one row per
repository, in the order they merge:

- **⋮⋮** to drag a row (or press the arrow keys on it) and change the order. Only the driver can, while no merge runs.
  The agent suggests an order, such as the API before the code that uses it.
- the repository's name, with `home` or a lock for one more private than home
- its branch and the branch it merges into, how far ahead and behind it is, and its pull request
- its checks, and whether it can merge

Open the pull requests as for any task. Each pull request still has its own **Merge** button on its page, for one
that's ready by itself, and lists the others in order with a link to the task.

**Merge all in order** stays off until every pull request is open, green and mergeable, and the line beside it says
what it waits for. It merges one pull request at a time, in order. If something changes partway, such as someone
pushing to a base branch, it stops at that pull request. The card then says what merged, why it stopped and what to do:
**Ask the agent to fix #30** adds a message to your reply, and **Merge the rest** carries on from there. Git can't
take back what's already merged. The chat records each merge, the home repository's too, and the stop.

You only see the rows of repositories whose code you can read. When some are hidden from you, the card leaves out the
count and Merge all, which only someone who can see every repository can use.

A task with only its home repository shows the usual Branch card.

## Who sees what

Everyone who can read the home repository's code can read the whole task, as for any task
([Who can see a task](/ai-workspace/sharing/#who-can-see-a-task)), including the names of the added repos and what the
agent writes about them. Links to an added repository, and the numbers of its pull requests, show only to people who can
read it. Outside the task, such as on an added repository's pull request page, a repository is never named to someone
who can't see it.
