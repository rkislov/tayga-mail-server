/* TMS attachment action for the official Mattermost Web App. */
(() => {
    const prefix = window.basename || '/mattermost';
    const russian = navigator.language.startsWith('ru');
    const label = russian ? 'Открыть в редакторе' : 'Open in editor';

    function button(label, onClick) {
        const element = document.createElement('button');
        element.type = 'button';
        element.textContent = label;
        element.onclick = onClick;
        return element;
    }

    async function open(file) {
        const dialog = document.createElement('dialog');
        Object.assign(dialog.style, {
            width: '96vw', height: '94vh', maxWidth: 'none', maxHeight: 'none',
            padding: '0', border: '1px solid var(--center-channel-color)', borderRadius: '8px',
            background: 'var(--center-channel-bg)', color: 'var(--center-channel-color)',
        });
        const layout = document.createElement('section');
        Object.assign(layout.style, {height: '100%', display: 'flex', flexDirection: 'column'});
        const header = document.createElement('header');
        Object.assign(header.style, {display: 'flex', alignItems: 'center', gap: '12px', padding: '10px 16px'});
        const title = document.createElement('strong');
        title.textContent = file.name;
        title.style.flex = '1';
        dialog.setAttribute('aria-label', file.name);
        const close = button(russian ? 'Закрыть' : 'Close', () => dialog.close());
        header.append(title, close);
        const status = document.createElement('p');
        status.setAttribute('role', 'status');
        status.style.padding = '8px 16px';
        status.textContent = russian ? 'Подключение к редактору…' : 'Connecting to the editor…';
        layout.append(header, status);
        dialog.append(layout);
        document.body.append(dialog);
        dialog.addEventListener('close', () => dialog.remove(), {once: true});
        dialog.showModal();
        try {
            const csrf = document.cookie.split('; ').find(value => value.startsWith('MMCSRF='))?.slice(7);
            const response = await fetch(prefix + '/api/v4/files/' + encodeURIComponent(file.id) + '/office?lang=' + (russian ? 'ru' : 'en'), {
                method: 'POST',
                headers: {'X-CSRF-Token': csrf || ''},
            });
            if (!response.ok) throw new Error('Editor session failed');
            const session = await response.json();
            if (!dialog.open) return;
            const endpoint = new URL(session.url);
            if (endpoint.protocol !== 'https:') throw new Error('HTTPS required');
            const frame = document.createElement('iframe');
            frame.title = file.name;
            frame.allow = 'clipboard-read; clipboard-write; fullscreen';
            frame.referrerPolicy = 'no-referrer';
            Object.assign(frame.style, {flex: '1', width: '100%', border: '0'});
            layout.append(frame);
            status.hidden = session.writable;
            status.textContent = russian ? 'Только просмотр' : 'Read only';
            if (session.provider === 'onlyoffice' || session.provider === 'r7') {
                if (endpoint.origin !== location.origin) throw new Error('Invalid editor origin');
                frame.src = endpoint.href;
                return;
            }
            frame.name = 'tms-chat-office-' + crypto.randomUUID();
            const form = document.createElement('form');
            form.hidden = true;
            form.method = 'POST';
            form.action = endpoint.href;
            form.target = frame.name;
            for (const key of ['access_token', 'access_token_ttl']) {
                const field = document.createElement('input');
                field.type = 'hidden';
                field.name = key;
                field.value = String(session[key]);
                form.append(field);
            }
            const send = (MessageId, Values = {}) => {
                frame.contentWindow?.postMessage(JSON.stringify({MessageId, SendTime: Date.now(), Values}), endpoint.origin);
            };
            const receive = event => {
                if (event.source !== frame.contentWindow || event.origin !== endpoint.origin) return;
                let data;
                try { data = typeof event.data === 'string' ? JSON.parse(event.data) : event.data; } catch { return; }
                if (data?.MessageId === 'UI_Close') dialog.close();
                if (data?.MessageId === 'Action_Save_Resp') {
                    status.hidden = false;
                    status.textContent = data.Values?.success === false ?
                        (russian ? 'Не удалось сохранить' : 'Save failed') : (russian ? 'Сохранено' : 'Saved');
                }
            };
            window.addEventListener('message', receive);
            dialog.addEventListener('close', () => window.removeEventListener('message', receive), {once: true});
            frame.onload = () => send('Host_PostmessageReady');
            if (session.writable) {
                header.insertBefore(button(russian ? 'Сохранить' : 'Save', () => send('Action_Save', {DontTerminateEdit: true, Notify: true})), close);
            }
            layout.append(form);
            form.submit();
            form.remove();
        } catch {
            status.hidden = false;
            status.textContent = russian ?
                'Не удалось открыть документ. Проверьте доступ к файлу и доступность редактора.' :
                'Could not open the document. Check file access and editor availability.';
        }
    }

    window.registerPlugin('tms-chat-office', {
        initialize(registry) {
            registry.registerFileDropdownMenuAction(
                file => !!file.post_id && /\.(odt|ods|odp|odg|docx?|xlsx?|pptx?|rtf|csv|txt)$/i.test(file.name),
                label,
                open,
            );
        },
    });
})();
