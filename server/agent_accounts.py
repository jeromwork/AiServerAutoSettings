#!/usr/bin/env python3
"""Аккаунты агентов сервера из мастер-конфига: профили connected-services Happier.

Вызывает `happier connect` от имени рабочего пользователя. Токен идёт только
через stdin (без argv, без tty), учётные данные профилей не читаются:
«подключён» = есть каталог профиля или квитанция apply.
"""
import json
import re

PROFILE = re.compile(r'^[a-zA-Z0-9][a-zA-Z0-9_:-]{0,63}$')
SECRET = re.compile(r'^[a-z0-9][a-z0-9._-]{0,63}$')
SERVICES = ('claude', 'codex', 'gemini')
FIELDS = {'id', 'service', 'label', 'token', 'hint', 'assignedTo'}
USER = re.compile(r'^[a-z_][a-z0-9_-]{0,31}$')
KINDS = ('subscription', 'apiKey')
# Codex: подписка ChatGPT импортируется из auth.json (CODEX_HOME во временном каталоге) через `connect codex --import`.
IMPORT = ('import os,sys,shutil,subprocess,tempfile\nd=tempfile.mkdtemp()\ntry:\n os.chmod(d,0o700)\n'
          ' fd=os.open(os.path.join(d,"auth.json"),os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)\n os.write(fd,sys.stdin.buffer.read());os.close(fd)\n'
          ' sys.exit(subprocess.run(sys.argv[1:],env=dict(os.environ,CODEX_HOME=d),stdin=subprocess.DEVNULL).returncode)\nfinally:\n shutil.rmtree(d,True)\n')
LOGIN_TIMEOUT = 900


class Error(Exception):
    pass


def require(ok, message):
    if not ok:
        raise Error(message)


def validate(accounts):
    require(isinstance(accounts, list), 'agentAccounts: нужен список.')
    require(len(accounts) <= 64, 'agentAccounts: слишком много аккаунтов.')
    seen = set()
    for item in accounts:
        require(isinstance(item, dict) and set(item) <= FIELDS, 'agentAccounts: неизвестное поле.')
        require(item.get('service') in SERVICES, 'agentAccounts: service — claude, codex или gemini.')
        require(isinstance(item.get('id'), str) and PROFILE.fullmatch(item['id']), 'agentAccounts: неверный id профиля.')
        label = item.get('label')
        require(isinstance(label, str) and 1 <= len(label) <= 100, 'agentAccounts: нужна метка (label) до 100 символов.')
        token = item.get('token')
        if token is not None:
            require(isinstance(token, dict) and set(token) <= {'secret', 'hint', 'kind'} and token.get('kind', 'subscription') in KINDS and isinstance(token.get('secret'), str)
                    and SECRET.fullmatch(token['secret']), 'agentAccounts: token — ссылка {"secret": "<имя>"}.')
            require(item['service'] != 'gemini', 'agentAccounts: для gemini токен не поддерживается, вход через браузер.')
        users = item.get('assignedTo', [])
        require(isinstance(users, list) and len(users) <= 64 and len(set(users)) == len(users)
                and all(isinstance(u, str) and USER.fullmatch(u) for u in users), 'agentAccounts: assignedTo — список уникальных имён пользователей.')
        key = (service_id(item), item['id'])
        require(key not in seen, 'agentAccounts: профиль повторяется.')
        seen.add(key)
    return accounts


def api_key(item):
    return (item.get('token') or {}).get('kind') == 'apiKey'


def service_id(item):
    """Сервис connected-services, под которым Happier хранит профиль (подписка, если не apiKey)."""
    if item['service'] == 'claude':
        return 'anthropic' if api_key(item) else 'claude-subscription'
    if item['service'] == 'codex':
        return 'openai' if api_key(item) else 'openai-codex'
    return 'antigravity'  # Gemini = Google Antigravity (agy): сервис Happier `antigravity`, команда `connect agy`


def key(item):
    return service_id(item) + '/' + item['id']


def labels(accounts):
    return {key(a): a['label'] for a in accounts or []}


def connect_args(item, binary):
    base = [binary, 'connect', 'agy' if item['service'] == 'gemini' else item['service'], '--profile', item['id']]
    if item.get('token'):
        if api_key(item):
            return base + ['--no-open', '--api-key']
        # Подписка Codex: токен = auth.json, импорт из временного CODEX_HOME.
        return base + ['--import', '--source', 'native'] if item['service'] == 'codex' else base + ['--no-open', '--setup-token']
    base.append('--no-open')
    if item['service'] == 'claude':
        return base + ['--oauth', '--paste']
    return base + ['--device'] if item['service'] == 'codex' else base + ['--paste']


def profile_dir(e, item, home):
    return e.s.path(home / '.happier/servers/cloud/daemon/connected-services/homes' / service_id(item) / item['id'])


def connected(e, item, home):
    d = profile_dir(e, item, home)
    return (d.is_dir() and not d.is_symlink()) or key(item) in e.receipts.get('agent-accounts', {}).get('done', [])


def stored_label(e, item, home):
    """Метка, записанная в настройках Happier Web (None — не включён/не записана)."""
    p = e.s.path(home / '.config/remoteagents/happier-web.json')
    try:
        return json.loads(p.read_text()).get('accountLabels', {}).get(key(item))
    except (OSError, ValueError, AttributeError):
        return None


def removed(e):
    """Профили, подключённые этим apply раньше, но убранные из конфига: только показать."""
    wanted = {key(a) for a in e.config.get('agentAccounts', [])}
    return sorted(set(e.receipts.get('agent-accounts', {}).get('known', [])) - wanted)


def reconcile_one(e, item, apply):
    part = 'agentAccounts:' + key(item)
    _, _, home = e.worker()
    binary = str(home / '.local/bin/happier')
    if connected(e, item, home):
        # Профиль не трогаем; расхождение метки правит только часть happierWeb.
        stored = stored_label(e, item, home)
        if stored is not None and stored != item['label']:
            if not apply:
                return e.row(part, 'change', 'метка «' + stored + '» → «' + item['label'] + '»; профиль не меняется')
            return e.row(part, 'ready', item['label'] + ': подключён; метка обновлена')
        return e.row(part, 'ready', item['label'] + ': подключён')
    mode = 'токен из секрета' if item.get('token') else 'вход через браузер'
    if not apply:
        return e.row(part, 'change', item['label'] + ': не подключён; будет подключён (' + mode + ')')
    if e.s.run(e.user_cmd(binary, '--version'), check=False).returncode != 0:
        return e.row(part, 'waiting', item['label'] + ': Happier CLI не установлен')
    access = e.s.path(home / '.happier/servers/cloud/access.key')
    if not access.is_file():
        return e.row(part, 'waiting', item['label'] + ': нужен вход в аккаунт Happier (happier auth login)')
    args = connect_args(item, binary)
    if item.get('token'):
        token = e.secret(item['token'], item['token']['secret'])
        require(item['service'] == 'codex' and not api_key(item) or not re.search(r'\s', token), 'agentAccounts: токен не должен содержать пробелов.')
        # setsid: без управляющего терминала CLI читает токен из stdin, а не из /dev/tty.
        if item['service'] == 'codex' and not api_key(item):
            require(isinstance(json.loads(token), dict), 'agentAccounts: токен подписки Codex — содержимое auth.json.')
            cmd = e.user_cmd('setsid', '-w', 'python3', '-I', '-c', IMPORT, *args)
            result = e.s.run(cmd, input=token, check=False, change=True, timeout=120)
        else:
            result = e.s.run(e.user_cmd('setsid', '-w', *args), input=token + '\n', check=False, change=True, timeout=120)
        code = result.returncode
    else:
        # Ссылка/код входа печатаются процессом как есть; ждём его завершения без опросов.
        code = e.s.login(e.user_cmd('setsid', '-w', *args), timeout=LOGIN_TIMEOUT)
    if code != 0:
        return e.row(part, 'error', item['label'] + ': подключение не завершено (код ' + str(code) + ')')
    record = e.receipts.get('agent-accounts', {})
    done = sorted(set(record.get('done', [])) | {key(item)})
    known = sorted(set(record.get('known', [])) | {key(item)})
    e.save_receipt('agent-accounts', {'done': done, 'known': known})
    return e.row(part, 'ready', item['label'] + ': подключён')


def note_removed(e, apply):
    extra = removed(e)
    if extra:
        e.row('agentAccountsRemoved', 'ready', 'убраны из конфига, но не удалены (удалять вручную): ' + ', '.join(extra))
    if apply:
        record = e.receipts.get('agent-accounts', {})
        known = sorted(set(record.get('known', [])) | {key(a) for a in e.config.get('agentAccounts', [])})
        if known != record.get('known', []):
            e.save_receipt('agent-accounts', {'done': record.get('done', []), 'known': known})
    return True
