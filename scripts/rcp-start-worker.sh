#!/bin/sh
# Запускает исполнителя в отдельной tmux-сессии w-<имя>.
# Использование: start-worker.sh <имя> <файл-брифа>
set -eu

if [ "$#" -ne 2 ]; then
  echo "использование: start-worker.sh <имя> <файл-брифа>" >&2
  exit 2
fi

name=$1
brief=$2
case "$name" in
  ''|*[!A-Za-z0-9._-]*|[!A-Za-z0-9]*)
    echo "недопустимое имя: $name" >&2
    exit 2
    ;;
esac

work_root=$(cd "$HOME/work/github" && pwd -P) || {
  echo "нет каталога $HOME/work/github" >&2
  exit 1
}
[ -f "$brief" ] && [ ! -L "$brief" ] || {
  echo "нет обычного файла-брифа: $brief" >&2
  exit 1
}
case "$brief" in
  /*) brief_abs=$brief ;;
  *) brief_abs="$PWD/$brief" ;;
esac
brief_dir=$(CDPATH= cd "$(dirname "$brief_abs")" && pwd -P)
brief_path="$brief_dir/$(basename "$brief_abs")"
case "$brief_path" in
  "$work_root"/*) ;;
  *)
    echo "бриф должен быть внутри $HOME/work/github" >&2
    exit 1
    ;;
esac

session="w-$name"
dir="$work_root/outputs/workers"
mkdir -p "$dir"
target="$dir/$name.md"
if [ "$brief_path" != "$target" ]; then
  cp "$brief_path" "$target"
fi

if tmux has-session -t "$session" 2>/dev/null; then
  if [ -x "$HOME/bin/rcp-quota-fallback" ]; then
    "$HOME/bin/rcp-quota-fallback" --reconcile-worker "$session" "$target" >/dev/null
  fi
  echo "уже есть: $session (tmux attach -t $session)"
  exit 0
fi

prompt="Ты исполнитель DeadNodes, tmux-сессия $session. Загрузи скилл deadnodes-worker-role и следуй ему. Бриф: $dir/$name.md. Контекст бери из RCP. Файлы вне ~/work/github не читай. Отвечай по-русски."
# Selection is host-side; it does not spend a Claude turn. A saved safe fallback
# makes new workers use the same available Codex subscription as the orchestrator.
router="$HOME/bin/rcp-quota-fallback"
[ -x "$router" ] || { echo "нет маршрутизатора: $router" >&2; exit 1; }
provider=$("$router" --select-provider) || {
  echo "нет доступного подтверждённого провайдера; запуск отложен" >&2
  exit 1
}
case "$provider" in
  codex)
    "$router" --launch-codex-worker "$session" "$target"
    ;;
  claude_code) tmux new-session -d -s "$session" -c "$work_root" "$HOME/bin/rcp-agent-parent" "$HOME/.local/bin/claude" "$prompt" ;;
  *) echo "неизвестный провайдер: $provider" >&2; exit 1 ;;
esac
echo "запущен: $session ($provider; tmux attach -t $session)"
