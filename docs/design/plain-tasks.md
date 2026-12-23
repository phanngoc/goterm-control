# Plain tasks: one request, one task

Decided by the owner on 2026-12-23. It replaces the epic > story > task
workflow of 2026-12-17 (`task-flow` plugin, PRs #384, #387, #395).

## Why

That workflow put every change through a leveled ticket with its own plan, a
review by another agent as a child task, a deploy, and a wake-up of each
parent. In its six days one room went from 3 tasks to 107 and from 4 runs to
181 (about $539 at API prices). 52 of the tasks were reviews. Seven were only
deploys: `deploy.sh all` refused while any turn was running, and with that many
tasks one always was, so merged work stayed off the gateways.

## Rules

1. A task is made when someone asks for one. One request is one task, whatever
   its size. Work an agent notices on the way is a line in its result.
2. One agent carries it: change, tests, reading its own diff, merge, deploy,
   report. No task for a review, a deploy or a check after it, unless the
   person names somebody else for that step.
3. Splitting is the exception, for large parts that really run at the same
   time. `coord.CreateSubTask` enforces it: at most `MaxOpenChildren` (3) open,
   and a sub-task is not split again.
4. A deploy waits for the running turns by itself (`scripts/deploy.sh`), and
   deploys that arrive meanwhile share one restart.

## What stays

The columns and functions behind levels, backlog and dependencies stay in
coord (`ticket.go`, `deps.go`): old rows still read correctly, and the board
shows the backlog column and the epic view only while such a ticket is open.
Pausing the queue, restarting a cancelled task and the Review column (a task
whose PR is waiting) are unchanged.

## The cost

Nobody else reads a change by default. The review rounds of that week did
find real security bugs, so ask for a second reader on anything that touches
permissions, the sandbox or secrets.
