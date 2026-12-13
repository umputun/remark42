# Remark42 [![Build Status](https://github.com/umputun/remark42/workflows/build/badge.svg)](https://github.com/umputun/remark42/actions) [![Image Size](https://img.shields.io/docker/image-size/umputun/remark42/master)](https://hub.docker.com/r/umputun/remark42) [![Go Report Card](https://goreportcard.com/badge/github.com/umputun/remark42)](https://goreportcard.com/report/github.com/umputun/remark42) [![Coverage Status](https://coveralls.io/repos/github/umputun/remark42/badge.svg?branch=master)](https://coveralls.io/github/umputun/remark42?branch=master) [![codecov](https://codecov.io/gh/umputun/remark42/branch/master/graph/badge.svg)](https://app.codecov.io/gh/umputun/remark42)

Remark42 is a self-hosted, lightweight and simple (yet functional) comment engine, which doesn't spy on users. It can be embedded into blogs, articles, or any other place where readers add comments.

- Social login via Google, Facebook, Microsoft, GitHub, Apple, X (Twitter), Yandex, Patreon, Discord, Telegram and custom OAuth2 providers
- Login via email
- Optional anonymous access
- Multi-level nested comments with both tree and plain presentations
- Import from Disqus, WordPress and Commento
- Markdown support with friendly formatter toolbar
- Moderator can remove comments and block users
- Voting, pinning and verification system
- Sortable comments
- Comments posted since the reader's last visit are highlighted
- Images upload with drag-and-drop
- Extractor for recent comments, cross-post
- RSS for all comments and each post
- Telegram, Slack, Webhook and email notifications for Admins (get notified for each new comment)
- Email and Telegram notifications for users (get notified when someone responds to your comment)
- Export data to JSON with automatic backups
- No external databases, everything embedded in a single data file
- Fully dockerized and can be deployed in a single command
- Self-contained executable can be deployed directly to Linux, Windows, macOS and FreeBSD
- Clean, lightweight and customizable UI with light and dark themes, and [a stylesheet of your own](https://remark42.com/docs/configuration/frontend/custom-styles/) on top
- Multi-site mode from a single instance
- Integration with automatic SSL (direct or via [Reproxy](https://remark42.com/docs/manuals/reproxy/))
- [Privacy focused](https://remark42.com/#privacy)

[Demo site](https://remark42.com/demo/) available with all authentication methods, including email auth and anonymous access.

<details><summary>Screenshots</summary>

Comments example:
![](screenshots/comments.png)

For admin screenshots see [Admin UI documentation](https://remark42.com/docs/manuals/admin-interface/)

</details>

All remark42 documentation is available [by the link](https://remark42.com/docs/getting-started/installation/).

## Contribution

Use [Discussions](https://github.com/umputun/remark42/discussions) for questions, setup help and ideas that still need discussion. Bug, documentation and translation fixes can go straight to a pull request; other changes need a maintainer's agreement first. See [CONTRIBUTING.md](CONTRIBUTING.md).

In order to start and work on the project locally in development mode check our contribution documentation for [backend](https://remark42.com/docs/contributing/backend/) and [frontend](https://remark42.com/docs/contributing/frontend/).

If you are interested in adding a new localization please check [these docs](https://remark42.com/docs/contributing/translations/).

## Related projects

- [A Helm chart for Remark42 on Kubernetes](https://github.com/groundhog2k/helm-charts/tree/master/charts/remark42)
- [django-remark42](https://github.com/petrochenkov-ak/django-remark42.py)
