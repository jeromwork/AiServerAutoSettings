#!/usr/bin/env bash
# Сторож «без таймеров»: каждое использование таймера/тикера/сна в не-тестовом коде обязано иметь
# на той же или предыдущей строке комментарий `// timer-ok: A|B <причина>` (A — дедлайн одной операции,
# B — короткий debounce после события; PENDING-OWNER запрещён — ошибка; EXCEPTION-OWNER — исключение владельца).
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
pat='time\.NewTicker|time\.Tick\(|time\.AfterFunc|time\.Sleep|time\.After\(|NewTimer'
bad=0
while IFS= read -r f; do
  PAT="$pat" awk -v F="$f" '
    { if ($0 ~ ENVIRON["PAT"] && $0 !~ /^[ \t]*\/\//) {
        if ($0 !~ /timer-ok: (A|B|EXCEPTION-OWNER)/ && prev !~ /timer-ok: (A|B|EXCEPTION-OWNER)/) {
          printf "%s:%d: %s\n", F, NR, $0; found=1 } }
      prev=$0 }
    END { exit found ? 1 : 0 }' "$f" || bad=1
done < <(grep -rlE "$pat" --include='*.go' . | grep -v '_test\.go$' | grep -v '^./third_party/' || true)
if grep -rn 'timer-ok: PENDING-OWNER' --include='*.go' . | grep -v '_test\.go:' | grep -v '^./third_party/'; then
  echo "notimers: PENDING-OWNER запрещён — заменить событием или получить решение владельца (EXCEPTION-OWNER)" >&2
  bad=1
fi
if [[ $bad -ne 0 ]]; then
  echo "notimers: места без пометки // timer-ok: A|B <причина> (см. выше)" >&2
  exit 1
fi
