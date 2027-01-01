# Tayga — universal communications platform

**Email, chat, SIP telephony, video meetings and teamwork on your own infrastructure.**

[Русский](README.md) · **English**
[Download latest release](https://github.com/rkislov/tayga-mail-server/releases/latest) · [Setup](docs/setup.md) · [User guide](docs/user-guide.md) · [Administrator guide](docs/admin-guide.md) · [Screenshots](docs/screenshots/README.md)

**Tayga** is an open-source universal communications platform for organizations. One workspace connects email, calendars, contacts, tasks, notes, files and team conversations with voice calls and video meetings. Organizations run it on their own infrastructure and manage domains, accounts, permissions and data storage.

The main `tayga-mail` application server brings together the workspace and administration. FlowSync connects supported mail and calendar clients. The platform includes a built-in SIP server and a separate `tayga-gomon` SFU for WebRTC meetings and screen sharing.

**Stable release 1.4.15.** Guests can join a video meeting with a link and PIN. Hosts can choose whether to use the waiting room. Active meetings can run beyond two hours. Outlook sync now preserves Inbox view settings more reliably. The home screen shows version 1.4.11. The other web screenshots show version 1.3.13. [GitHub release](https://github.com/rkislov/tayga-mail-server/releases/tag/v1.4.15) · [Release notes](docs/release-1.4.15.md) · [Installation](docs/setup.md).

[Platform overview](docs/platform.md) · [SIP telephony](docs/sip.md) · [Native media server and meetings](docs/gomon.md)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/horizon-1.4.11-dark.jpg">
  <img alt="Tayga Horizon home screen with the inbox, today’s meetings and tasks" src="docs/screenshots/horizon-1.4.11.jpg" width="1600">
</picture>

## Why Tayga

- **Control over your data.** Choose where the server runs, how data is stored, who can access it and how it is backed up.
- **A shared workspace for everyday work.** Move between email, meetings, documents and conversations from one navigation menu. The platform also includes a browser phone and native video meetings.
- **A calm interface without advertising.** Light panels, soft green accents, artwork by Alisa Kislova, appearance settings and a sidebar that collapses to icons. The interface supports Russian and English.
- **Familiar email clients.** Standard SMTP, IMAP, POP3 and DAV protocols, with FlowSync for supported ActiveSync and EWS workflows.
- **Multiple organizations in one installation.** Central management of organizations, domains, users, quotas and administrative roles.
- **Open code and straightforward deployment.** Written in Go, with the web interface embedded in the executable. New installations use PostgreSQL. Connect additional services as needed.

## Features

### Email

Folders, search, HTML messages, attachments, drafts, signatures, flags and bulk actions. The inbox shows 25 messages per page by default. Mail rules and automatic replies help manage incoming messages; delegation grants separate permissions for mailbox access.

Server features include SMTP/Submission/SMTPS, IMAP/IMAPS, POP3/POP3S, ManageSieve, domain and mailbox aliases, distribution groups, quotas, archiving, delivery retries and non-delivery notifications. External mailboxes can be collected over IMAP or POP3.

[Aliases](docs/mail-aliases.md) · [Rules](docs/setup-filters.md) · [External mailboxes](docs/external-mail.md) · [Archive and search](docs/mail-archive-search.md)

### Calendars, contacts, tasks and notes

Day, week and month views, invitations, recurring meetings and external calendar subscriptions. Contacts and the organization directory help people find colleagues. Tasks and notes keep plans, text and attachments alongside email. CalDAV and CardDAV connect compatible applications.

![Tayga weekly calendar](docs/screenshots/platform-2026-12-03/calendar.jpg)

[Scheduling and invitations](docs/calendar-scheduling.md) · [Organization directory](docs/organization-directory.md)

### Files and documents

Personal files and shared spaces, folders, search, version history, trash, permissions and sharing links. WebDAV provides access from compatible clients. View images and PDFs in the browser; connect an external Collabora Online, ONLYOFFICE or R7 server to edit office documents.

[Files and office integrations](docs/files-and-office.md)

### Team chat

A built-in Mattermost-compatible service provides direct messages, public and private channels, search and attachments. Web chat includes avatars, presence statuses, image previews and file-format icons. Conversations can be connected to meetings and shared working materials.

![Tayga team channel](docs/screenshots/platform-2026-12-03/chat.jpg)

[Mattermost compatibility](docs/mattermost-compatibility.md) · [Bot setup](docs/mattermost-bots.md) · [Video meetings](docs/vks.md)

### SIP telephony

The built-in SIP server connects IP phones, a browser WebRTC phone and carrier trunks. Organizations assign extensions and route inbound and outbound calls. Voicemail, IVR, queues, callbacks, agent statuses and a supervisor panel support call handling.

External calling requires a configured carrier trunk. IP phones and media paths depend on network rules, NAT and TLS. See the [SIP guide](docs/sip.md) for deployment modes and limitations.

![Tayga browser phone with a connected extension](docs/screenshots/platform-2026-12-03/sip-phone.jpg)

### Native SFU and video meetings

Meetings use [Gomon](https://altlinux.space/saratovmost/gomon) by Anton Palgunov (toxblh) with LiveKit. The `tayga-gomon` adapter connects Tayga clients, SIP and H.323 to LiveKit. [Deployment and migration](docs/gomon.md).

![Gomon / LiveKit meeting with two demonstration participants](docs/screenshots/platform-2026-12-03/meeting-room.jpg)

![Gomon / LiveKit media-node administration](docs/screenshots/platform-2026-12-03/sfu.jpg)

SFU deployments require media nodes with private HTTPS control and reachable WebRTC transport, with TURN configured where needed. Separately deployed Jitsi Meet with Videobridge and Kontur Talk spaces remain alternative video providers.

[Deploy Gomon / LiveKit](docs/gomon.md) · [Video providers](docs/vks.md)

### Agents and DeepSeek API

A native TMS workspace provides a searchable agent catalog, private conversations and history, prompt skills and model settings. DeepSeek, native Ollama, OpenAI (ChatGPT) and other OpenAI-compatible APIs are supported. Configuration belongs to tenant + domain; histories belong to each user. No paid Mattermost license is required. This independent TMS implementation does not include a native iPhone Agents screen or MCP tools.

Agents can download files from public HTTP(S) links, create temporary documents, spreadsheets, presentations, and diagrams, and run private tasks on a schedule.

[Setup and limits](docs/mattermost-agents.md) · [Domain administrator guide](docs/domain-admin-guide.md)

### Boards and Playbooks — experimental

Original Boards and the Tayga Playbooks community fork run as separately installed modules. Each tenant/domain uses one collaboration database with separate schemas and login roles for Boards and Playbooks. Files and settings are isolated by product. Boards and cards, playbook creation, status changes and run completion were validated with the community bundles. Advanced automations, attachments and mobile UX still need acceptance.

[Setup and limitations](docs/mattermost-products.md) · [Playbooks fork and builds](https://github.com/rkislov/tms-playbooks/releases/tag/v2.9.7-tms.1)

### Mail protection and sign-in

SPF, DKIM, DMARC and ARC, TLS, delivery policies, rate limits and quarantine. Connect Rspamd for spam analysis and ClamAV or another supported scanner for antivirus checks. Administrators configure how the server handles each result.

Sign-in options include TOTP, WebAuthn passkeys, LDAP and OIDC integrations. WebAuthn protects web sign-in; mail-client access is governed separately. The web console also manages certificates, including ACME issuance.

[Protection and access settings](docs/admin-guide.md) · [Certificates](docs/ca.md)

### Administration

The web console brings together organizations, domains, users, classes of service, server settings, monitoring and certificates. The outbound queue and delivery log help investigate delays and failures; message details show related events and available SMTP replies.

Operational features include Prometheus metrics, data migration and encrypted full backups with verification and restore. High-availability guides describe one active Tayga instance, failover management and shared or replicated state.

![Tayga platform monitoring](docs/screenshots/platform-2026-12-03/monitor.jpg)

[Delivery logs](docs/mail-delivery-logs.md) · [Migration](docs/migration.md) · [Scheduled mail backups](docs/backup-center.md) · [Monitoring and retention](docs/reliability.md) · [Full SQLite backups](docs/backup-full.md) · [High availability](docs/ha.md)

## Compatibility and integrations

- **Mail applications:** SMTP, IMAP and POP3, with Autodiscover and Mozilla autoconfig for client setup.
- **Calendars, contacts and files:** CalDAV, CardDAV and WebDAV.
- **FlowSync** supports a subset of ActiveSync and EWS operations. Experimental MAPI/HTTP support is available for classic Outlook. See [client compatibility](docs/flowsync-compatibility.md) and [MAPI operations and limitations](docs/flowsync-rops.md).
- **Thunderbird:** the Tayga extension is included in the [release](https://github.com/rkislov/tayga-mail-server/releases/latest), with a separate [guide](extensions/thunderbird-tayga/README.md).
- **Telephony:** SIP phones and carrier trunks, with a WebRTC browser phone.
- **Video:** native Gomon / LiveKit, with separately configured Jitsi Meet and Kontur Talk as alternative providers.
- **Infrastructure:** LDAP/OIDC, Prometheus, optional S3/MinIO storage and external spam, antivirus, office-editing and video services.

Available integrations depend on configuration. Mattermost API and plugin support have [documented compatibility boundaries](docs/mattermost-plugins.md).

## Installation

1. Download the archive for your platform and its checksums from [GitHub Releases](https://github.com/rkislov/tayga-mail-server/releases/latest).
2. Prepare PostgreSQL, your domain, DNS, TLS and data directories using the [setup guide](docs/setup.md).
3. Create a configuration from the [example](configs/tayga.example.yaml), set your own initial administrator credentials and start the service.
4. Open the web interface. Most mail and integration settings are under **Administration → Server**.

Published releases include archives for Linux and macOS (amd64/arm64), Windows (amd64/arm64) and FreeBSD (amd64). Native amd64/arm64 [DEB/RPM packages for Ubuntu, Astra Linux, ALT, CentOS Stream and RED OS](docs/linux-packages.md) include systemd and logrotate configuration.

The example configuration is intended for initial setup. If you use the demonstration account `admin@example.com` / `changeme`, replace it before exposing the server.

### Build from source

The following commands build the published stable version. Use the Go version specified in that version's `go.mod`; prebuilt web assets are included.

```bash
git clone https://github.com/rkislov/tayga-mail-server.git
cd tayga-mail-server
git checkout v1.4.15
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tayga-mail ./cmd/tayga
# Separate media node for video meetings:
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o tayga-gomon ./cmd/tayga-gomon
./tayga-mail version
./tayga-mail menu -config /path/to/tayga.yaml
```

To modify the interface, run `npm --prefix frontend ci` and `npm --prefix frontend run build`. Run server tests with `CGO_ENABLED=0 go test ./...`. See the [architecture](docs/architecture.md), [frontend documentation](frontend/README.md) and [console menu](docs/cli-menu.md) for details.

## Documentation and development

- [User guide](docs/user-guide.md) — everyday workflows with screenshots.
- [Administrator guide](docs/admin-guide.md) — configuration and operation.
- [Interface gallery](docs/screenshots/README.md) — personal workspace and administration.
- [Platform components](docs/platform.md), [SIP](docs/sip.md) and [Gomon / LiveKit](docs/gomon.md) — architecture and release components.
- [Stable release 1.4.15](https://github.com/rkislov/tayga-mail-server/releases/tag/v1.4.15) and [roadmap](docs/roadmap.md).
- [Product comparison](docs/product-comparison.md) — a separate review with dates and sources.

Most detailed guides are currently in Russian; the [architecture overview](docs/architecture.md) is in English. Screenshots show the running application with demonstration data. Roadmap items describe planned work, not features included in the current release.

## Author and licenses

**Created by Roman Sergeyevich Kislov (Кислов Роман Сергеевич, [@rkislov](https://github.com/rkislov)).** Report bugs and suggestions through [Issues](https://github.com/rkislov/tayga-mail-server/issues), and propose changes through pull requests from forks. Direct repository changes and release publication are maintained by the owner, `rkislov`.

The server and FlowSync are licensed under [Apache License 2.0](LICENSE); the web frontend source is under [GPL-3.0](frontend/LICENSE). Third-party terms are listed in [NOTICE](NOTICE) and the corresponding license files.

Interface background artwork is by **Alisa Kislova (Алиса Кислова)**. See the [wallpaper credits](assets/wallpapers/README.md) for individual image attribution.

Agents are also available through Mattermost DMs with shared conversation threads. Scoped TMS tools support SearXNG/Brave search, the current user’s mail and joined channels; delivery requires a separate single-use confirmation.
