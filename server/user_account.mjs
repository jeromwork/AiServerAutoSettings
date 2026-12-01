// Вход пользователя контейнера в СВОЙ аккаунт Happier ключом восстановления (создаёт аккаунт, если его ещё нет).
// stdin: {"key": "<ключ>", "serverUrl"?, "webappUrl"?}; stdout: только публичный id аккаунта. Ключ нигде не сохраняется:
// на диск пишутся лишь учётные данные терминала (через установленный пакет Happier) в ~/.happier.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import crypto from 'node:crypto';
import { pathToFileURL } from 'node:url';

function normalizeKey(value) {
    const text = value.trim();
    if (/^[A-Za-z0-9_-]{43}=?$/.test(text)) { const b = Buffer.from(text, 'base64url'); if (b.length === 32) return b; }
    const clean = text.toUpperCase().replace(/0/g, 'O').replace(/1/g, 'I').replace(/8/g, 'B').replace(/9/g, 'G').replace(/[\s-]/g, '');
    if (!/^[A-Z2-7]{52}$/.test(clean)) throw Error('key');
    let bits = 0, acc = 0; const out = [];
    for (const c of clean) { acc = (acc << 5) | 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'.indexOf(c); bits += 5; if (bits >= 8) { bits -= 8; out.push((acc >>> bits) & 255); } }
    return Buffer.from(out);
}
async function loadVendor(root) {
    const files = fs.readdirSync(path.join(root, 'package-dist'));
    const persistenceFile = files.find(x => /^persistence-.*\.mjs$/.test(x));
    if (!persistenceFile) throw Error('vendor-layout');
    const protocol = await import(pathToFileURL(path.join(root, 'node_modules/@happier-dev/protocol/dist/index.js')));
    const mod = await import(pathToFileURL(path.join(root, 'package-dist', persistenceFile)));
    const persistence = Object.values(mod).find(x => x && typeof x.readCredentials === 'function' && typeof x.writeCredentialsDataKey === 'function');
    if (!persistence) throw Error('vendor');
    return { protocol, persistence };
}
async function main() {
    let raw = ''; for await (const chunk of process.stdin) { raw += chunk; if (raw.length > 4096) throw Error('input'); }
    const input = JSON.parse(raw);
    const home = os.homedir();
    const endpoint = new URL(input.serverUrl || 'https://api.happier.dev');
    const web = new URL(input.webappUrl || 'https://app.happier.dev');
    if (endpoint.protocol !== 'https:' || web.protocol !== 'https:') throw Error('url');
    const seed = normalizeKey(input.key);
    const signing = crypto.createPrivateKey({ key: Buffer.concat([Buffer.from('302e020100300506032b657004220420', 'hex'), seed]), format: 'der', type: 'pkcs8' });
    const pub = crypto.createPublicKey(signing).export({ format: 'der', type: 'spki' }).subarray(-32);
    process.env.HAPPIER_HOME_DIR = path.join(home, '.happier');
    // HAPPIER_SERVER_URL не задаём: иначе учётные данные уйдут в отдельный профиль env_*, а служба ra-happier читает профиль cloud.
    delete process.env.HAPPIER_SERVER_URL; delete process.env.HAPPIER_WEBAPP_URL;
    const root = path.dirname(fs.realpathSync(path.join(home, '.local/bin/happier')));
    const { protocol, persistence } = await loadVendor(root);
    const api = async (route, body, token) => {
        const r = await fetch(endpoint.origin + route, { method: body ? 'POST' : 'GET', headers: { 'Content-Type': 'application/json', ...(token ? { Authorization: 'Bearer ' + token } : {}) }, body: body ? JSON.stringify(body) : undefined, signal: AbortSignal.timeout(20000) });
        if (!r.ok) throw Error('http ' + r.status);
        return r.json();
    };
    const challenge = crypto.randomBytes(32), b64 = x => Buffer.from(x).toString('base64');
    const body = { publicKey: b64(pub), challenge: b64(challenge), signature: b64(crypto.sign(null, challenge, signing)) };
    const features = await api('/v1/features');
    const machineKey = protocol.deriveAccountMachineKeyFromRecoverySecret(seed);
    const contentPrivate = crypto.createPrivateKey({ key: Buffer.concat([Buffer.from('302e020100300506032b656e04220420', 'hex'), Buffer.from(machineKey)]), format: 'der', type: 'pkcs8' });
    const contentKey = crypto.createPublicKey(contentPrivate).export({ format: 'der', type: 'spki' }).subarray(-32);
    if (features?.features?.sharing?.contentKeys?.enabled === true) {
        body.contentPublicKey = b64(contentKey);
        body.contentPublicKeySig = b64(crypto.sign(null, protocol.createAccountContentPublicKeyBindingMessage(contentKey), signing));
    }
    const { token } = await api('/v1/auth', body);
    if (typeof token !== 'string' || !token) throw Error('auth');
    const existing = await persistence.readCredentials();
    if (!existing) await persistence.writeCredentialsDataKey({ token, publicKey: contentKey, machineKey });
    else if (existing.encryption?.type !== 'dataKey' || !Buffer.from(existing.encryption.machineKey).equals(Buffer.from(machineKey))) throw Error('credential-mismatch');
    else await persistence.writeCredentialsTokenOnly({ token });
    const id = crypto.createHash('sha256').update(pub).update(endpoint.origin).digest('hex');
    process.stdout.write(JSON.stringify({ ok: true, account: id }) + '\n');
}
main().catch(e => { process.stderr.write('Happier: вход не выполнен (' + (e && e.message ? String(e.message).slice(0, 40) : 'ошибка') + ')\n'); process.exitCode = 1; });
