'use strict';

const form = document.getElementById('credentials');
const statusText = document.getElementById('status');
const next = document.getElementById('continue');
const confirmKey = document.getElementById('confirm');
let pending;

async function post(operation, fields) {
    const response = await fetch('/mattermost/api/v4/users/login/passkey/' + operation, {
        method: 'POST',
        credentials: 'same-origin',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify(fields),
    });
    const data = await response.json();
    if (!response.ok) {
        throw new Error(data.message || 'Не удалось войти в Tayga Chat.');
    }
    return data;
}

function decode(value) {
    const base64 = value.replace(/-/g, '+').replace(/_/g, '/');
    return Uint8Array.from(atob(base64), (char) => char.charCodeAt(0));
}

function encode(value) {
    return btoa(String.fromCharCode(...new Uint8Array(value))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

form.addEventListener('submit', async (event) => {
    event.preventDefault();
    if (!window.PublicKeyCredential || !navigator.credentials) {
        statusText.textContent = 'Ключи доступа в этом приложении недоступны. Откройте Mattermost в браузере.';
        return;
    }
    next.disabled = true;
    statusText.textContent = '';
    try {
        pending = await post('begin', {email: form.elements.email.value, password: form.elements.password.value});
        form.elements.password.value = '';
        form.hidden = true;
        confirmKey.hidden = false;
        confirmKey.focus();
    } catch (error) {
        statusText.textContent = error.message;
    } finally {
        next.disabled = false;
    }
});

confirmKey.addEventListener('click', async () => {
    confirmKey.disabled = true;
    statusText.textContent = '';
    try {
        const {challenge, session_id, options} = pending;
        const publicKey = {...options.publicKey, challenge: decode(options.publicKey.challenge)};
        if (publicKey.allowCredentials) {
            publicKey.allowCredentials = publicKey.allowCredentials.map((credential) => ({...credential, id: decode(credential.id)}));
        }
        const credential = await navigator.credentials.get({publicKey});
        const assertion = credential.response;
        await post('finish', {challenge, session_id, credential: {
            id: credential.id,
            rawId: encode(credential.rawId),
            type: credential.type,
            response: {
                clientDataJSON: encode(assertion.clientDataJSON),
                authenticatorData: encode(assertion.authenticatorData),
                signature: encode(assertion.signature),
                userHandle: assertion.userHandle ? encode(assertion.userHandle) : null,
            },
        }});
        window.location.replace('/mattermost/');
    } catch (error) {
        statusText.textContent = error.name === 'NotAllowedError' ? 'Подтверждение ключом отменено.' : error.message;
        if (error.name !== 'NotAllowedError') {
            pending = undefined;
            confirmKey.hidden = true;
            form.hidden = false;
            form.elements.password.focus();
        }
    } finally {
        confirmKey.disabled = false;
    }
});
