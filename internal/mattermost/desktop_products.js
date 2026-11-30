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

    const {createElement: h, useEffect, useRef, useState} = window.React;
    const routes = {boards: '/boards', playbooks: '/playbooks', agents: '/agents'};
    const glyphs = {boards: 'product-boards', playbooks: 'product-playbooks', agents: 'creation-outline'};
    const linkEvent = 'tms-space-link:' + kind;
    const linkLabel = local('Привязка к пространству', 'Link to a space');

    function SpaceLink({item, onClose, onSaved}) {
        const [spaces, setSpaces] = useState(null);
        const [space, setSpace] = useState('');
        const [board, setBoard] = useState('');
        const [error, setError] = useState('');
        const [saving, setSaving] = useState(false);

        useEffect(() => {
            let active = true;
            async function load() {
                const available = await api('/tms/desktop-spaces');
                const entries = await Promise.all(available.map(async entry => ({
                    ...entry,
                    links: await api('/tms/space-products?space_id=' + encodeURIComponent(entry.id)),
                })));
                if (!active) return;
                const current = entries.find(entry => entry.links.some(link => link.kind === kind && link.item_id === item));
                const linked = current?.links.find(link => link.kind === kind && link.item_id === item);
                setSpace(current?.id || '');
                setBoard(linked?.board_id || '');
                setSpaces(entries);
            }
            load().catch(failure => { if (active) setError(failure.message); });
            return () => { active = false; };
        }, [item]);

        async function submit(event) {
            event.preventDefault();
            setSaving(true);
            try {
                await api('/tms/space-products', 'PUT', {kind, item_id: item, space_id: space, board_id: space ? board : ''});
                onSaved();
            } catch (failure) {
                setError(failure.message);
                setSaving(false);
            }
        }

        const boards = spaces?.find(entry => entry.id === space)?.links.filter(link => link.kind === 'boards') || [];
        return h('form', {onSubmit: submit, className: 'form-inline', style: {
            display: 'flex', flexWrap: 'wrap', gap: '8px', alignItems: 'center', padding: '10px 20px',
            background: 'var(--center-channel-bg)', borderBottom: '1px solid rgba(var(--center-channel-color-rgb), .12)',
        }},
        error && h('span', {role: 'alert'}, error),
        !spaces && !error && h('span', {role: 'status'}, local('Загрузка…', 'Loading…')),
        spaces && h('select', {
            className: 'form-control', 'aria-label': local('Общее пространство', 'Shared space'),
            value: space, onChange: event => { setSpace(event.target.value); setBoard(''); },
        }, h('option', {value: ''}, local('Без привязки', 'No link')),
        ...spaces.map(entry => h('option', {key: entry.id, value: entry.id}, entry.name))),
        spaces && kind === 'playbooks' && space && h('select', {
            className: 'form-control', 'aria-label': local('Доска пространства', 'Space board'),
            value: board, onChange: event => setBoard(event.target.value),
        }, h('option', {value: ''}, local('Только пространство', 'Space only')),
        ...boards.map(entry => h('option', {key: entry.item_id, value: entry.item_id}, entry.title))),
        spaces && h('button', {type: 'submit', className: 'btn btn-primary btn-sm', disabled: saving},
            local('Сохранить привязку', 'Save link')),
        h('button', {type: 'button', className: 'btn btn-tertiary btn-sm', onClick: onClose}, local('Отмена', 'Cancel')));
    }

    function ProductFrame() {
        const frame = useRef(null);
        const [url, setURL] = useState('');
        const [status, setStatus] = useState(local('Загрузка…', 'Loading…'));
        const [item, setItem] = useState('');

        useEffect(() => {
            let mounted = true;
            api('/tms/desktop-product-session', 'POST', {kind}).then(result => {
                if (!mounted) return;
                const launch = new URL(result.url, location.origin);
                if (launch.origin !== location.origin || !new RegExp('^/mm/[a-z0-9]{26}/' + kind + '$').test(launch.pathname)) {
                    throw new Error(local('Адрес раздела недоступен.', 'Product URL unavailable.'));
                }
                setURL(launch.pathname + launch.search + (ru ? '' : '&lang=en'));
                setStatus('');
            }).catch(error => { if (mounted) setStatus(error.message); });
            return () => { mounted = false; };
        }, []);

        useEffect(() => {
            function beginLink() {
                let path = '';
                try {
                    path = frame.current?.contentWindow?.location.pathname || '';
                } catch { /* External content has no product to link. */ }
                const pattern = kind === 'boards' ? /\/boards\/team\/[a-z0-9]{26}\/([a-z0-9]{26,27})(?:\/|$)/ :
                    /\/playbooks\/playbooks\/([a-z0-9]{26,27})(?:\/|$)/;
                const id = path.match(pattern)?.[1];
                if (!id) {
                    setItem('');
                    setStatus(local('Сначала откройте доску или сценарий.', 'Open a board or playbook first.'));
                    return;
                }
                setStatus('');
                setItem(id);
            }
            window.addEventListener(linkEvent, beginLink);
            return () => window.removeEventListener(linkEvent, beginLink);
        }, []);

        return h('main', {className: 'tms-native-product', style: {
            display: 'flex', flexDirection: 'column', width: '100%', height: '100%', minHeight: 0,
        }},
            status && h('p', {role: 'status', style: {padding: '12px 20px', margin: 0}}, status),
            item && h(SpaceLink, {key: item, item, onClose: () => setItem(''), onSaved: () => {
                setItem('');
                setStatus(local('Привязка сохранена', 'Link saved'));
            }}),
            url && h('iframe', {ref: frame, title: labels[kind], src: url, style: {flex: '1', width: '100%', minHeight: 0, border: 0}}));
    }

    async function openAgentConversation(agent) {
        const conversation = await api('/tms/agents/conversations', 'POST', {agent_id: agent.id});
        if (!/^[a-z0-9]{26}$/.test(conversation.root_id || '')) {
            throw new Error(local('Диалог недоступен', 'Conversation unavailable'));
        }
        const teams = await api('/users/me/teams');
        const team = teams[0]?.name || '';
        const permalink = /^[a-z0-9_-]+$/.test(team) ? '/' + team + '/pl/' : '/_redirect/pl/';
        location.assign(prefix + permalink + conversation.root_id);
    }

    function AgentCatalog() {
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

        return h('main', {className: 'tms-native-product', style: {padding: '24px', overflow: 'auto', height: '100%'}},
            status && h('p', {role: 'status'}, status),
            agents.length > 0 && h('ul', {className: 'list-group', style: {maxWidth: '600px'}},
                agents.map(agent => h('li', {key: agent.id, className: 'list-group-item', style: {
                    display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: '16px',
                }}, h('strong', null, agent.name), h('button', {
                    type: 'button', className: 'btn btn-primary btn-sm', disabled: opening,
                    'aria-label': local('Открыть диалог с ', 'Open chat with ') + agent.name,
                    onClick: () => open(agent),
                }, local('Открыть диалог', 'Open chat'))))));
    }

    if (!document.getElementById('tms-native-product-header')) {
        const style = document.createElement('style');
        style.id = 'tms-native-product-header';
        style.textContent = `
            #root:has(.tms-native-product) #global-header {
                background-color: var(--sidebar-teambar-bg, var(--sidebar-bg));
            }
            .tms-native-product {
                background-color: var(--center-channel-bg);
                color: var(--center-channel-color);
            }
            #global-header .tms-product-link {
                color: var(--sidebar-text);
                background-color: rgba(var(--sidebar-text-rgb), .12);
            }
            #global-header .tms-product-link:hover,
            #global-header .tms-product-link:focus-visible {
                background-color: rgba(var(--sidebar-text-rgb), .22);
            }
        `;
        document.head.append(style);
    }

    window.registerPlugin(id, {
        initialize(registry) {
            const label = labels[kind];
            const route = routes[kind];
            const open = () => window.WebappUtils.browserHistory.push(route);
            registry.registerProduct({
                baseURL: route,
                switcherLinkURL: route,
                switcherIcon: glyphs[kind],
                switcherText: label,
                mainComponent: function ProductPage() {
                    useEffect(() => {
                        const previousTitle = document.title;
                        document.title = label;
                        return () => {
                            if (document.title === label) document.title = previousTitle;
                        };
                    }, []);
                    return h(kind === 'agents' ? AgentCatalog : ProductFrame);
                },
                headerCentreComponent: () => h('h1', {style: {
                    margin: 0, fontSize: '16px', fontWeight: '600', color: 'var(--sidebar-text)',
                }}, label),
                headerRightComponent: kind === 'agents' ? undefined : () => h('button', {
                    type: 'button', className: 'btn btn-tertiary btn-sm tms-product-link',
                    onClick: () => window.dispatchEvent(new Event(linkEvent)),
                }, linkLabel),
            });
            registry.registerAppBarComponent({
                iconUrl: new URL('icon.png', script).pathname, action: open, tooltipText: label,
            });
            registry.registerMainMenuAction(label, open);
        },
    });
})();
