# Changelog

## 1.0.0

- First version: an inbox table per user with a row policy on the caller's JWT claims, the app API (list, mark read,
  mark all read, unread count), the operator function `admin` (send to one user, a list of users, every user or an
  e-mail domain), the exports `notify` and `unread_count`, a daily retention job, the panel page **Inbox** (stats, a
  send form with a user picker, a chart, the log of sends), and an optional push through fcm-push (`also_push`).
