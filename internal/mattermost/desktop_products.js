/* Tayga products for the official Mattermost Web App. */
(() => {
    'use strict';
    const script = new URL(document.currentScript.src);
    const plugin = script.pathname.match(/\/(tms-desktop-(boards|playbooks|agents))\/main\.js$/);
    if (!plugin) return;
    const [, id, kind] = plugin;
    const prefix = window.basename || '/mattermost';
    const ru = navigator.language.startsWith('ru');
    const local = (russian, english) => ru ? russian : english;
    const labels = {
        boards: local('Доски', 'Boards'),
        playbooks: local('Сценарии', 'Playbooks'),
        agents: local('Агенты ИИ', 'AI Agents'),
    };

    async function api(path, method = 'GET', payload) {
        const csrf = document.cookie.split('; ').find(value => value.startsWith('MMCSRF='))?.slice(7) || '';
        const headers = {'X-CSRF-Token': csrf};
        if (payload !== undefined) headers['Content-Type'] = 'application/json';
        const response = await fetch(prefix + '/api/v4' + path, {method, headers, body: JSON.stringify(payload)});
        const result = await response.json().catch(() => ({}));
        if (!response.ok) throw new Error(result.message || local('Действие недоступно', 'Action unavailable'));
        return result;
    }

    function el(tag, text, styles) {
        const node = document.createElement(tag);
        if (text) node.textContent = text;
        if (styles) Object.assign(node.style, styles);
        return node;
    }

    function action(label, handler) {
        const button = el('button', label);
        button.type = 'button';
        button.className = 'btn btn-tertiary';
        button.onclick = handler;
        return button;
    }

    function openDialog(title) {
        const dialog = el('dialog', '', {
            width: '94vw', height: '92vh', maxWidth: 'none', maxHeight: 'none',
            borderRadius: '8px', border: '1px solid var(--center-channel-color)',
            padding: '0', background: 'var(--center-channel-bg)', color: 'var(--center-channel-color)',
        });
        dialog.setAttribute('aria-label', title);
        const layout = el('section', '', {height: '100%', display: 'flex', flexDirection: 'column'});
        const bar = el('header', '', {display: 'flex', alignItems: 'center', gap: '12px', padding: '8px 16px'});
        const close = action(local('Закрыть', 'Close'), () => dialog.close());
        const status = el('p', '', {padding: '4px 16px', margin: '0'});
        status.setAttribute('role', 'status');
        bar.append(el('strong', title, {flex: '1'}), close);
        layout.append(bar, status);
        dialog.append(layout);
        document.body.append(dialog);
        dialog.addEventListener('close', () => dialog.remove(), {once: true});
        dialog.showModal();
        return {dialog, layout, bar, close, status};
    }

    async function linkProduct(kind, frame, view) {
        const path = frame.contentWindow.location.pathname;
        const pattern = kind === 'boards' ? /\/boards\/team\/[a-z0-9]{26}\/([a-z0-9]{26,27})(?:\/|$)/ :
            /\/playbooks\/playbooks\/([a-z0-9]{26,27})(?:\/|$)/;
        const item = path.match(pattern)?.[1];
        if (!item) {
            view.status.textContent = local('Сначала откройте доску или сценарий.', 'Open a board or playbook first.');
            return;
        }
        if (view.linkForm) {
            view.linkForm.remove();
            view.linkForm = null;
            return;
        }
        const form = el('form', '', {display: 'flex', flexWrap: 'wrap', alignItems: 'center', gap: '10px', padding: '8px 16px'});
        view.linkForm = form;
        const space = el('select');
        space.setAttribute('aria-label', local('Общее пространство', 'Shared space'));
        space.add(new Option(local('Без привязки', 'No link'), ''));
        const board = el('select');
        board.setAttribute('aria-label', local('Доска пространства', 'Space board'));
        const spaces = await api('/tms/desktop-spaces');
        for (const entry of spaces) space.add(new Option(entry.name, entry.id));
        const bySpace = new Map(await Promise.all(spaces.map(async entry =>
            [entry.id, await api('/tms/space-products?space_id=' + encodeURIComponent(entry.id))])));
        for (const [id, links] of bySpace) {
            if (links.some(link => link.kind === kind && link.item_id === item)) space.value = id;
        }
        const current = bySpace.get(space.value)?.find(link => link.kind === kind && link.item_id === item);
        function boardOptions() {
            board.replaceChildren(new Option(local('Только пространство', 'Space only'), ''));
            board.hidden = kind !== 'playbooks' || !space.value;
            if (board.hidden) return;
            for (const link of bySpace.get(space.value) || []) {
                if (link.kind === 'boards') board.add(new Option(link.title, link.item_id));
            }
        }
        space.onchange = boardOptions;
        boardOptions();
        board.value = current?.board_id || '';
        const save = action(local('Сохранить привязку', 'Save link'), async () => {
            save.disabled = true;
            try {
                await api('/tms/space-products', 'PUT', {kind, item_id: item, space_id: space.value, board_id: space.value ? board.value : ''});
                view.status.textContent = local('Привязка сохранена', 'Link saved');
                form.remove();
                view.linkForm = null;
            } catch (error) {
                view.status.textContent = error.message;
            } finally {
                save.disabled = false;
            }
        });
        form.append(space, board, save);
        view.status.after(form);
    }

    async function openAgentConversation(agent) {
        const conversation = await api('/tms/agents/conversations', 'POST', {agent_id: agent.id});
        if (!/^[a-z0-9]{26}$/.test(conversation.root_id || '')) {
            throw new Error(local('Диалог недоступен', 'Conversation unavailable'));
        }
        const team = location.pathname.slice(prefix.length).match(/^\/([a-z0-9_-]+)\/(?:channels|messages)\//)?.[1];
        const permalink = team ? '/' + team + '/pl/' : '/_redirect/pl/';
        location.assign(prefix + permalink + conversation.root_id);
    }

    function AgentCatalog() {
        const {createElement: h, useEffect, useState} = window.React;
        const [agents, setAgents] = useState([]);
        const [status, setStatus] = useState(local('Загрузка…', 'Loading…'));
        const [opening, setOpening] = useState(false);

        useEffect(() => {
            let mounted = true;
            api('/tms/agents').then(data => {
                if (!mounted) return;
                const active = (data.catalog?.agents || []).filter(agent => agent.enabled);
                setAgents(active);
                setStatus(active.length ? '' : local('Нет доступных агентов.', 'No agents available.'));
            }).catch(error => {
                if (mounted) setStatus(error.message);
            });
            return () => { mounted = false; };
        }, []);

        async function open(agent) {
            setOpening(true);
            try {
                await openAgentConversation(agent);
            } catch (error) {
                setStatus(error.message);
                setOpening(false);
            }
        }

        return h('section', {style: {display: 'grid', gap: '8px', padding: '16px', justifyItems: 'start'}},
            status && h('p', {role: 'status'}, status),
            agents.map(agent => h('button', {
                key: agent.id, type: 'button', className: 'btn btn-tertiary', disabled: opening,
                onClick: () => open(agent),
            }, agent.name)));
    }

    async function openProduct(kind) {
        const view = openDialog(labels[kind]);
        view.status.textContent = local('Загрузка…', 'Loading…');
        try {
            const {url} = await api('/tms/desktop-product-session', 'POST', {kind});
            if (!view.dialog.open) return;
            if (!new RegExp('^/mm/[a-z0-9]{26}/' + kind + '\\?desktop=1$').test(url)) throw new Error('Invalid product URL');
            const frame = el('iframe', '', {flex: '1', width: '100%', border: '0'});
            frame.title = labels[kind];
            frame.src = url + (ru ? '' : '&lang=en');
            view.layout.append(frame);
            view.status.textContent = '';
            view.bar.insertBefore(action(local('Привязка к пространству', 'Space link'), () => {
                linkProduct(kind, frame, view).catch(error => {
                    view.status.textContent = error.message;
                    view.linkForm = null;
                });
            }), view.close);
        } catch (error) {
            view.status.textContent = error.message;
        }
    }

    window.registerPlugin(id, {
        initialize(registry, store) {
            const label = labels[kind];
            const iconUrl = new URL('icon.png', script).pathname;
            if (kind === 'agents') {
                const {rhsComponent} = registry.registerAppBarComponent({
                    iconUrl, tooltipText: label, rhsComponent: AgentCatalog, rhsTitle: label,
                });
                registry.registerMainMenuAction(label, () => store.dispatch(rhsComponent.toggleRHSPlugin));
                return;
            }
            const open = () => openProduct(kind);
            registry.registerAppBarComponent({iconUrl, action: open, tooltipText: label});
            registry.registerMainMenuAction(label, open);
        },
    });
})();
