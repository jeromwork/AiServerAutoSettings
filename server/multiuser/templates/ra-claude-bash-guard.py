#!/usr/bin/env python3
"""PreToolUse-хук Claude Code (matcher Bash): блокирует обходы обёрток тяжёлого — node_modules/.bin, node .../tsc, полный путь к npm/npx.
Ставит ra-agent-rules-apply. Блок = код выхода 2 + сообщение в stderr. Команды `ssh pc "..."` (запуск на ПК) пропускаются."""
import json
import re
import sys

try:
    cmd = (json.load(sys.stdin).get('tool_input') or {}).get('command') or ''
except Exception:
    sys.exit(0)

# то, что уходит на ПК, — разрешено: вырезаем аргумент `ssh [опции] pc "..."`
scan = re.sub(r"""\bssh\s+(?:-\S+\s+(?:\S+\s+)?)*pc\s+("(?:[^"\\]|\\.)*"|'[^']*')""", ' ', cmd)

TOOLS = r'(?:tsc|vue-tsc|vite|nuxi|nuxt|vitest|jest|eslint|webpack|next|playwright|turbo|nx)'
rules = [
    (r'ALLOW_HEAVY_HERE', 'обход обёрток — только для человека'),
    (r'node_modules/(?:\.bin/|[^\s/]+/(?:bin|lib)/)', 'запуск из node_modules'),
    (r'\bnode(?:js)?\s+(?:--?\S+\s+)*\S*' + TOOLS + r'(?:\.c?m?js)?(?:\s|$)', 'запуск инструмента через node'),
    (r'(?:/usr/bin/(?:npm|npx)\b|/usr/lib/node_modules/npm/bin/)', 'вызов npm/npx по полному пути мимо обёртки'),
    (r'\bcorepack\b', 'corepack'),
]
for rx, why in rules:
    if re.search(rx, scan):
        sys.stderr.write('Заблокировано (%s): тяжёлое в контейнере не запускается — только на ПК: '
                         'mutagen sync flush && ssh pc "cd /d <папка проекта на ПК> && <команда>". '
                         'Правило — «Тяжёлое — только на компьютере» в ~/.claude/CLAUDE.md.\n' % why)
        sys.exit(2)
sys.exit(0)
