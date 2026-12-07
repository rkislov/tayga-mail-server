(() => {
    'use strict';

    const {createElement: h, useEffect, useRef, useState} = window.React;
    const {createPortal} = window.ReactDOM;
    const {useSelector} = window.ReactRedux;
    const base = window.basename || '/mattermost';

    const useLocale = () => window.ReactIntl.useIntl().locale;

    const language = locale => locale.startsWith('ru') ? 'ru' : 'en';
    const localize = locale => (ru, en) => language(locale) === 'ru' ? ru : en;
    const activeChannel = state => state.entities.channels.currentChannelId;
    const icon = name => h('i', {className: 'icon icon-' + name, 'aria-hidden': true});

    async function request(path, {data, signal, method = data === undefined ? 'GET' : 'POST'} = {}) {
        const csrf = document.cookie.split('; ').find(value => value.startsWith('MMCSRF='))?.slice(7) || '';
        const headers = {'X-CSRF-Token': csrf};
        if (data !== undefined) headers['Content-Type'] = 'application/json';
        const response = await fetch(base + '/api/v4' + path, {method, headers, signal, body: JSON.stringify(data)});
        const result = await response.json().catch(() => ({}));
        if (!response.ok) throw new Error(result.message || response.statusText);
        return result;
    }

    function useAgents() {
        const user = useSelector(state => state.entities.users.currentUserId);
        const [catalog, setCatalog] = useState(null);
        useEffect(() => {
            if (!user) return undefined;
            return subscribeAgents(user, setCatalog);
        }, [user]);
        return catalog?.user === user ? catalog.agents : [];
    }

    // One catalog request per signed-in account, shared by every mounted entry point.
    let catalogRequest;
    function subscribeAgents(user, update) {
        if (catalogRequest?.user !== user) {
            catalogRequest = {
                user,
                promise: request('/tms/agents').then(result => ({
                    user, agents: (result.catalog?.agents || []).filter(agent => agent.enabled && agent.tools?.includes('chat_read')),
                })).catch(() => ({user, agents: []})),
            };
        }
        let subscribed = true;
        catalogRequest.promise.then(catalog => {
            if (subscribed) update(catalog);
        });
        return () => { subscribed = false; };
    }

    function insightLabels(t, since) {
        return {
            summary: t(since ? 'Сводка новых сообщений' : 'Сводка последних сообщений', since ? 'Summarize new messages' : 'Summarize recent messages'),
            tasks: t('Найти задачи', 'Find action items'),
            questions: t('Найти открытые вопросы', 'Find open questions'),
        };
    }

    window.registerPlugin('tms-channel-tools', {
        initialize(registry, store) {
            let insight = null;
            let pending;
            const listeners = new Set();
            function updateInsight(value) {
                insight = value;
                listeners.forEach(listener => listener());
            }
            function InsightPanel() {
                const [state, setState] = useState(insight);
                useEffect(() => {
                    const refresh = () => setState(insight);
                    listeners.add(refresh);
                    refresh();
                    return () => listeners.delete(refresh);
                }, []);
                const t = localize(useLocale());
                if (!state) return null;
                return h('section', {className: 'tms-insight-result', 'aria-live': 'polite'},
                    h('h3', null, state.title),
                    h('p', {className: 'tms-insight-agent'}, state.agent),
                    state.error ? h('p', {role: 'alert'}, state.error) :
                        h('div', {className: 'tms-insight-answer'}, state.loading ? t('Готовим ответ…', 'Generating…') :
                            state.answer || t('В выбранном диапазоне нет сообщений.', 'There are no messages in this range.')),
                );
            }

            const {showRHSPlugin} = registry.registerRightHandSidebarComponent(
                InsightPanel, h(InsightPanelTitle),
            );

            function InsightPanelTitle() {
                return localize(useLocale())('Спросить ИИ', 'Ask AI');
            }

            function openInsight(data, title, agent) {
                pending?.abort();
                const current = new AbortController();
                pending = current;
                updateInsight({title, agent, loading: true});
                store.dispatch(showRHSPlugin);
                request('/tms/channel-insights', {data, signal: current.signal}).then(result => {
                    if (pending === current) updateInsight({title, agent, answer: result.answer});
                }).catch(error => {
                    if (!current.signal.aborted) updateInsight({title, agent, error: error.message});
                });
            }

            let viewer = store.getState().entities.users.currentUserId;
            const unsubscribe = store.subscribe(() => {
                const user = store.getState().entities.users.currentUserId;
                if (viewer === user) return;
                viewer = user;
                pending?.abort();
                pending = undefined;
                updateInsight(null);
                catalogRequest = undefined;
            });
            this.unsubscribe = () => {
                unsubscribe();
                pending?.abort();
                catalogRequest = undefined;
            };

            function InsightsMenu({channel, thread, since = 0, placement}) {
                const locale = useLocale();
                const t = localize(locale);
                const agents = useAgents();
                const [selected, setSelected] = useState('');
                const [open, setOpen] = useState(false);
                const [anchor, setAnchor] = useState(null);
                const wrapper = useRef(null);
                const menu = useRef(null);
                const button = useRef(null);
                const first = useRef(null);
                const label = t('Спросить ИИ', 'Ask AI');
                const agent = agents.find(entry => entry.id === selected) || agents[0];
                const actions = insightLabels(t, since);
                const floating = placement === 'separator';

                useEffect(() => {
                    if (!open) return undefined;
                    first.current?.focus({preventScroll: true});
                    function outside(event) {
                        if (!wrapper.current?.contains(event.target) && !menu.current?.contains(event.target)) setOpen(false);
                    }
                    function reposition(event) {
                        if (!(event.target instanceof Node) || !menu.current?.contains(event.target)) setOpen(false);
                    }
                    document.addEventListener('pointerdown', outside);
                    if (floating) {
                        window.addEventListener('scroll', reposition, true);
                        window.addEventListener('resize', reposition);
                    }
                    return () => {
                        document.removeEventListener('pointerdown', outside);
                        window.removeEventListener('scroll', reposition, true);
                        window.removeEventListener('resize', reposition);
                    };
                }, [open, floating]);

                function toggle() {
                    if (!open && floating) {
                        const rect = button.current.getBoundingClientRect();
                        const left = Math.max(8, Math.min(rect.left, window.innerWidth - 308));
                        const vertical = window.innerHeight - rect.bottom >= 275 ?
                            {top: rect.bottom + 3} : {top: 'auto', bottom: window.innerHeight - rect.top + 3};
                        setAnchor({left, ...vertical});
                    }
                    setOpen(!open);
                }

                if (!agent || !channel) return null;
                const menuContent = open && h('div', {
                    ref: menu, className: 'tms-insight-menu' + (floating ? ' tms-insight-menu-floating' : ''),
                    style: floating ? anchor : undefined, role: 'group', 'aria-label': label,
                },
                h('label', {className: 'tms-insight-model'},
                    t('Сгенерировать с помощью', 'Generate with'),
                    h('select', {
                        ref: first, className: 'form-control input-sm', value: agent.id,
                        onChange: event => setSelected(event.target.value),
                    }, agents.map(entry => h('option', {value: entry.id, key: entry.id}, entry.name)))),
                ...Object.entries(actions).map(([action, title]) => h('button', {
                    key: action, type: 'button',
                    onClick: () => {
                        setOpen(false);
                        button.current?.focus();
                        openInsight({channel_id: channel, thread_id: thread || '', agent_id: agent.id, action, since, language: language(locale)}, title, agent.name);
                    },
                }, icon({summary: 'message-text-outline', tasks: 'check', questions: 'help-circle-outline'}[action]), title)),
                h('p', null, t('Ответ появится в правой панели и будет виден только вам.', 'Only you can see the response in the right sidebar.')),
                );
                return h('div', {
                    ref: wrapper, className: 'tms-insight-control tms-insight-' + placement,
                    onKeyDown: event => {
                        if (open && event.key === 'Escape') {
                            event.stopPropagation();
                            setOpen(false);
                            button.current?.focus();
                        }
                    },
                },
                h('button', {
                    ref: button, type: 'button', className: 'btn btn-sm tms-insight-trigger',
                    title: label, 'aria-label': label, 'aria-expanded': open, onClick: toggle,
                }, icon('creation-outline'), floating && label),
                menuContent && (floating ? createPortal(menuContent, document.body) : menuContent));
            }

            function HeaderActions({channel, archived}) {
                const t = localize(useLocale());
                const [available, setAvailable] = useState(false);
                const [calling, setCalling] = useState(false);
                const [status, setStatus] = useState(null);
                const path = '/tms/channel-call?channel_id=' + encodeURIComponent(channel);
                useEffect(() => {
                    if (archived) return undefined;
                    const abort = new AbortController();
                    request(path, {signal: abort.signal}).then(result => setAvailable(result.available)).catch(() => {});
                    return () => abort.abort();
                }, [path, archived]);

                async function call() {
                    setCalling(true);
                    setStatus(null);
                    try {
                        const result = await request(path, {method: 'POST'});
                        const url = new URL(result.url, window.location.origin);
                        if (!['https:', 'http:'].includes(url.protocol)) throw new Error(t('Некорректная ссылка на звонок.', 'Invalid call link.'));
                        setStatus({url: url.href, message: t('Ссылка на звонок отправлена в канал.', 'The call link was posted in the channel.')});
                    } catch (error) {
                        setStatus({error: error.message});
                    } finally {
                        setCalling(false);
                    }
                }

                const newWindow = t('Открыть в новом окне', 'Open in new window');
                return h('span', {className: 'tms-channel-header-actions'},
                    !archived && available && h('button', {
                        type: 'button', className: 'btn btn-sm tms-channel-call',
                        onClick: call, disabled: calling,
                    }, icon('video-outline'), t('Позвонить', 'Start a call')),
                    h('a', {
                        className: 'btn btn-sm btn-icon tms-channel-popout',
                        href: window.location.href, target: '_blank', rel: 'noopener noreferrer',
                        'aria-label': newWindow, title: newWindow,
                    }, icon('open-in-new')),
                    status && h('span', {className: 'tms-call-status', role: status.error ? 'alert' : 'status'},
                        status.error || status.message,
                        status.url && h('a', {href: status.url, target: '_blank', rel: 'noopener noreferrer'},
                            t('Присоединиться к звонку', 'Join the call')),
                        h('button', {className: 'btn btn-icon btn-xs', type: 'button', onClick: () => setStatus(null),
                            'aria-label': t('Закрыть', 'Dismiss')}, icon('close'))),
                );
            }

            function ChannelChrome() {
                const locale = useLocale();
                const channel = useSelector(activeChannel);
                const archived = useSelector(state => Boolean(state.entities.channels.channels[channel]?.delete_at));
                const [hosts, setHosts] = useState({});
                useEffect(() => {
                    function locate() {
                        const header = document.querySelector('#channel-header');
                        const tools = header?.dataset.channelid === channel ? header.querySelector('.flex-parent') : null;
                        const info = tools?.querySelector('#channelHeaderInfo .channel-header__icons');
                        const brand = document.getElementById('channel_view') ?
                            document.querySelector('#global-header button[aria-controls="product-switcher-menu"]') : null;
                        setHosts(previous => previous.tools === tools && previous.brand === brand && previous.info === info ? previous : {tools, brand, info});
                    }
                    locate();
                    const observer = new MutationObserver(locate);
                    observer.observe(document.getElementById('root') || document.body, {
                        subtree: true, childList: true, attributes: true, attributeFilter: ['data-channelid'],
                    });
                    return () => observer.disconnect();
                }, [channel]);

                return h(window.React.Fragment, null,
                    hosts.brand && createPortal(h('span', {className: 'tms-channels-brand'},
                        icon('product-channels'), localize(locale)('Каналы', 'Channels')), hosts.brand),
                    hosts.info?.closest('#channel-header')?.dataset.channelid === channel && createPortal(
                        h(InsightsMenu, {key: channel, channel, placement: 'header'}), hosts.info,
                    ),
                    hosts.tools?.closest('#channel-header')?.dataset.channelid === channel && createPortal(
                        h(HeaderActions, {key: channel, channel, archived}), hosts.tools,
                    ),
                );
            }

            registry.registerTranslations(locale => {
                const t = localize(locale);
                return {
                    'sidebar_left.channel_navigator.jumpTo': t('Найти каналы и людей', 'Find channels and people'),
                };
            });
            registry.registerGlobalComponent(ChannelChrome);
            registry.registerNewMessagesSeparatorActionComponent(({channelId, threadId, lastViewedAt}) =>
                h(InsightsMenu, {channel: channelId, thread: threadId, since: lastViewedAt || 0, placement: 'separator'}));
            registry.registerPostEditorActionComponent(function ComposerInsights({draft}) {
                const current = useSelector(activeChannel);
                return h(InsightsMenu, {key: draft?.rootId || draft?.channelId || current,
                    channel: draft?.channelId || current, thread: draft?.rootId, placement: 'composer'});
            });
        },

        uninitialize() {
            this.unsubscribe?.();
        },
    });
})();
