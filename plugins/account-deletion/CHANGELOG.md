# Changelog

## 1.1.0

- Panel page **Requests** from a ui function (`account-deletion-ui`, reachable only from the panel): stats, tabs
  by status, a paged table with approve, reject and delete now (with a confirmation) and a detail dialog. A
  rejection from the panel names the panel user in the note.

## 1.0.0

- First version: request, cancel and status for the signed-in user; an operator function (list, approve, reject,
  delete-now); the cron job `process-due` (one transaction per user); an anonymous audit log; Overview page.
