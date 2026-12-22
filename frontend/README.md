# Frontend

Source lives in `frontend/` (Tailwind v4). Built assets are embedded from
`internal/frontend/dist` via `//go:embed`.

```bash
cd frontend && npm install && npm run build
```

App shell: mail / calendar / contacts / files + settings & admin. i18n ru|en
(`tayga.lang`). Default theme is **тайга**; backdrop under **Внешний вид**:
тайга, космос, город, колязин, храм на Нерли, москва-сити (`tayga.theme`).
Backdrop art © Алиса Кислова (except moscow) · Apache-2.0.

`npm run build` builds the local editor and assets, minifies CSS via Tailwind and combines and minifies classic scripts with Terser. Top-level names stay available to the mobile shell and the editor.
Edit `internal/frontend/dist/index.html` for markup (not copied by `npm run build`).

## Personal space 1.0.0

`src/shell.css` imports the base components in `workspace.css`, the light and
dark themes in `dawn.css` and the chat layout in `dawn-chat.css`.
`personal-space.js` mounts the header and navigation. `horizon.js` builds the
desktop home page from existing mail, calendar and task data. The local
landscapes, Onest and Manrope fonts and their licenses in `assets/dawn/` are
copied by `build-brand.cjs`. `workspace-views.js` composes user workspaces and
`workspace-admin.js` composes administrative tables and detail panes. Existing
controllers own data and actions. `workspace-locale.js` translates presentation
labels without translating user content.

Mail and administration keep collapsible sidebars. Other applications use
the full desktop width. The dashboard and task list share the per-account
preference to show completed tasks in this browser. The phone control shows
web availability separately from a registered SIP client. At widths up to
900px it becomes a drawer, and list/reader panes are shown sequentially. The
application supports light/dark/system modes, backgrounds, accents, and list
density. The mail list defaults to 25 entries.

The canonical tree symbol is `assets/tayga-tree.svg`; `build-brand.cjs` copies it
for the shared header/login symbol and favicon. Build output also includes local
CKEditor, PDF.js, and their licenses; no remote font service is required.

## Related

- Public file shares: compose large attach (≥10 MiB) → upload + `/s/{token}` link
- Vacation UI under **Фильтры**
- Thunderbird add-on: `extensions/thunderbird-tayga/`

## Configuration catalog and calendar

Server settings are grouped into five categories. All 27 config sections open in typed modal forms, with help beside each parameter. `/api/v1/admin/settings` supplies a schema derived from Go config structs; `internal/settings/field_help.json` supplies Russian labels and explanations. Tests require help for every field, including empty domain maps and component arrays. Storage settings and `mailstore.root` remain read-only bootstrap parameters.

The month calendar supports single-click day navigation and double-click event creation with that day's date. Enter opens a day; Shift+Enter creates an event. Invitations live in a separate inbox dialog with a pending count.

On a disposable seeded server only, run `node scripts/check-admin-calendar.mjs` to check modal forms, saves, domain lists, calendar clicks and the invitation inbox. The check saves test settings; use `TMS_URL` and `CHROME_PATH` to override the local server and browser.

### Почтовые папки

Системные имена IMAP сохраняются в протоколе, а интерфейс переводит их по роли. «Входящие» всегда первые. Управление папками открывается отдельным модальным окном: стрелки сохраняют порядок в базе для учётной записи, пользовательские папки можно создать, переименовать и удалить после подтверждения. Системные и общие папки защищены от этих операций на API и в хранилище. Почта проверяет изменение счётчиков каждые 15 секунд, пока раздел открыт.

Браузерная проверка: `node scripts/check-mail-folders.mjs` — только на временной установке с seed-аккаунтом. Она создаёт и удаляет тестовую папку и обновляет скриншоты модального окна.

### Проверка компоновки

`node scripts/check-ui-layout.mjs` проверяет все разделы на ширинах 390, 768, 1024, 1440, 1920 px, равную ширину списка писем и области чтения на широких экранах, форму CoS без внутренней прокрутки на desktop и модальные формы переноса. Параметры миграции скрыты до выбора типа импорта; пароль очищается при закрытии, ошибки отображаются внутри формы, прогресс автоматически обновляется раз в 5 секунд. В CoS лимиты и возможности разделены на группы; Escape и «Отмена» закрывают форму, Tab остаётся внутри окна.

Calendar menu items have a properties dialog for name, description and color, user grants (`read` / `write`), and an optional read-only public ICS subscription. Public links use random tokens, can be rotated or disabled, and stop working immediately after revocation. Shared users cannot change collection properties or grants. Calendar URLs keep their stable internal collection names when their display names change.

The header includes Light / Auto / Dark controls. Auto follows the OS preference live and the choice persists locally. Files support desktop file/folder drops (including nested and empty folders), dragging entries into folders, keyboard/right-click/ellipsis action menus, rename/delete, and ZIP downloads of folders. Mattermost provides channels, direct messages, and saved messages in the web client and PWA.

Run `node scripts/check-calendar-files-theme.mjs` against a disposable seeded instance to check calendar publication/revocation, theme following, bot token retention, nested folder drops, renaming, deleting and ZIP download. It temporarily publishes the local test calendar and creates/deletes test files. Do not run against production.

Notes use a bounded document editor, separate bullet/numbered/checklist controls and compact attachment cards. Enter adds a checklist item; Enter on an empty item returns to text. Checkbox state, mixed paragraphs/lists, formatting and drawing references survive server round trips. Autosave requests run serially and use the latest ETag; failed/conflicting saves keep local edits. Switching notes flushes edits first. Uploading or removing attachments refreshes only the attachment list. Downloads use authenticated requests, and drawing opens in its own modal.

`node scripts/check-notes-editor.mjs` exercises real note persistence, list entry and checkbox state, concurrent saving/uploads, attachment downloads/deletion, long desktop/mobile documents and failed-save retention. Use a disposable seeded server; the script creates and deletes a test note.

## Rich mail editor

Welcome mail and ordinary compose share a locally hosted CKEditor 5 build pinned in `package.json`. `build-mail-editor.cjs` copies the self-contained browser module, stylesheet, Russian translation and license texts into embedded assets. The GPL configuration retains CKEditor attribution and uses no CDN or premium plugins. `src/rich-mail-editor.js` provides the shared setup and photo adapter. Photo files are resized/re-encoded locally, embedded in versioned welcome HTML and converted to CID MIME parts by the server when sending normal mail. See [welcome mail](../docs/welcome-mail.md) for limits and API behavior.

Browser checks: `node scripts/check-welcome-editor.mjs`, `node scripts/check-rich-mail-compose.mjs`. Both load the actual bundled editor and use disposable mocked API state; they do not send external mail.

Делегирование почты и календаря: [права, сценарий секретаря и протокольные границы](../docs/delegation.md). Браузерная проверка `node scripts/check-delegation.mjs` покрывает оба режима отправки, изменение/отзыв прав и мобильное окно на мок API.
