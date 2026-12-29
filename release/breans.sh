#!/bin/sh
# Breans — My Computer on this computer: connect it, run the worker, start it at login.
#
#   breans connect         connect with the one command of the page and a confirmation in the browser (D-177)
#   breans enroll          connect with the one-use code from the page, by hand (a place without a browser)
#   breans start           run the worker in this window (the shim restarts it when a release was switched)
#   breans status          show local release, pairing, Work preference and worker state without a network request
#   breans diagnostics     preview a small local support report
#   breans stop            stop local workers; keep the saved login autostart setting
#   breans uninstall       stop the program and remove its versioned files after confirmation
#   breans update [--cli]  check the signed feed; --cli also stages both signed provider copies
#   breans autostart on    run it at login (launchd on macOS, systemd --user on Linux)
#   breans autostart off   stop the background service and remove its login autostart
#   breans restart         restart the worker service (interrupts the turns that run now)
#   breans passcode reset  reset the private-chat code through this connected computer
#   breans provider-key gemini|deepseek [--remove]  save a local SDK key from stdin or remove it
#   breans variables [list|set NAME|remove NAME]  manage variables locally, value on stdin only
#   breans reset           forget this computer's key (to connect it as a new computer)
#   breans work on|off     run the local Work core beside the worker (off by default; takes effect at the next start)
#   breans workcore ...    run a command of the local Work core (folder, works, state), after the program checked
#                                 the work core against its signed release
#   breans folders [allow PATH|write NAME|readonly NAME|forget NAME]  show, add or remove the folders the assistant may read on this computer
#   breans devices [allow CODE|forget CODE]  show, approve or forget the phones and browsers that may open full access to this
#                                 computer; the code is the one the device shows
#   breans screen install|prepare|start|status|stop  install TailRemote or serve this Mac's screen over the owner's tailnet
#
# The executors (codex, claude, gemini, deepseek, or none for a computer connected with its program alone) are the ones the server approves for
# this computer now: the program asks it at each start, so a provider added on the page "Breans — My Computer" needs no new pairing; BREANS_EXECUTORS=codex,claude (or
# HOST_PERSONAL_EXECUTOR) before start narrows them, and an executor the computer is not connected for is left out with a
# warning, never sent to the Orchestrator, which would refuse the whole computer.
#
# This script runs from current/ under BREANS_HOME, which the shim (bin/breans) sets. The shim is what
# autostart runs, so a switch of the release never changes the entry that the service starts.
# Secrets stay in $BREANS_HOME/computer (mode 700). The connection
# code is read from the keyboard, never from the command line, so it does not reach
# shell history or the process list.
set -eu

case "${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}" in ru*) lang=ru ;; *) lang=en ;; esac
say() { if [ "$lang" = ru ]; then printf '%s\n' "$1"; else printf '%s\n' "$2"; fi; }
die() { if [ "$lang" = ru ]; then printf 'Ошибка: %s\n' "$1" >&2; else printf 'Error: %s\n' "$2" >&2; fi; exit 1; }

[ -n "${BREANS_HOME:-}" ] || die "запускайте программу через bin/breans (переменная BREANS_HOME не задана)." \
  "run the program through bin/breans (BREANS_HOME is not set)."
home_dir=$BREANS_HOME
bin_dir=$home_dir/bin
prog_dir=$home_dir/current
computer_dir=$home_dir/computer
label=com.breans-my-computer.worker
unit_name=breans-my-computer-worker.service

# identity_env exports the computer's identity into the current shell. It runs only where the shell is about to
# exec the worker, or in a subshell.
identity_env() {
  [ -f "$computer_dir/host-id" ] || die "компьютер ещё не подготовлен. Выполните команду установки со страницы «Breans — My Computer»." \
    "this computer is not prepared yet. Run the install command from the page \"Breans — My Computer\"."
  HOST_ID=$(cat "$computer_dir/host-id")
  unset HOST_PROVIDER_VAULT_KEY HOST_PROVIDER_VAULT_PREVIOUS_KEYS
  HOST_PROVIDER_VAULT_KEY_ID=device-v2
  export HOST_ID HOST_PROVIDER_VAULT_KEY_ID
}

# Runs "$@" with the computer's identity in the environment of that one process.
with_identity() {
  (
    identity_env
    "$@"
  )
}

decode_base64() {
  printf '%s' "$1" | base64 -d 2>/dev/null || printf '%s' "$1" | base64 -D 2>/dev/null
}

valid_url() { case "$1" in http://*|https://*) case "$1" in *[!A-Za-z0-9.:/_-]*) return 1 ;; *) return 0 ;; esac ;; *) return 1 ;; esac; }

secure() {
  umask 077
  owned_dir "$computer_dir" && owned_dir "$computer_dir/machine" || ambiguous_layout "$computer_dir"
  [ -f "$computer_dir/vault.key" ] && [ -f "$computer_dir/orch-url" ] || die "Нет прежнего подключения для переноса." "No legacy pairing to secure."
  for f in vault.key orch-url identity.next machine/machine-key.json machine/device-key.json machine/device-v2.json; do
    check_optional_file "$computer_dir/$f"
  done
  tmp=$(mktemp "$computer_dir/.identity.XXXXXXXX") || exit 1
  if ! with_identity "$prog_dir/hostpair" -action secure -key-root "$computer_dir/machine" > "$tmp"; then
    rm -f "$tmp"
    die "Не удалось открыть ключи. Прежние данные сохранены." "Cannot open the credentials. Previous data has been kept."
  fi
  stop_local keep
  mv "$tmp" "$computer_dir/identity.next"
  say "Новый ключ подготовлен. Выполните свежую команду подключения со страницы «Мой компьютер» и подтвердите код в браузере." \
    "New key prepared. Run a fresh install command from My Computer and confirm the code in the browser."
}

generate() {
  action=generate
  if [ -e "$computer_dir/machine/device-key.json" ] || [ -L "$computer_dir/machine/device-key.json" ]; then
    action=public
  fi
  tmp=$(mktemp "$computer_dir/.identity.XXXXXXXX") || exit 1
  if ! with_identity "$prog_dir/hostpair" -action "$action" -key-root "$computer_dir/machine" > "$tmp" || [ ! -s "$tmp" ]; then
    rm -f "$tmp"
    return 1
  fi
  mv "$tmp" "$computer_dir/identity.json"
}

# own_login_answer prints yes or no for the owner's answer to «use my sign-in in Claude/Codex» read from the terminal (D-165 item 1,
# review r4-computer U01): Enter is the default yes; y, yes and their Russian forms answer yes and n, no and theirs answer no in any letter case and
# with surrounding spaces; anything else is asked again, three times at most. The end of the input or no clear answer is no:
# consent is never assumed.
own_login_answer() {
  own_login_blank=" $(printf '\t\r')"
  tries=0
  while [ "$tries" -lt 3 ]; do
    tries=$((tries + 1))
    printf '%s ' "$(say 'Использовать ваш вход в Claude/Codex на этом компьютере? [Y/n]' 'Use your sign-in in Claude/Codex on this computer? [Y/n]')" >&2
    IFS= read -r answer || { printf 'no\n'; return 0; }
    # Spaces, tabs and a carriage return around the answer are dropped by the shell itself: no tool that could fail on the
    # bytes of a non-ASCII answer (and leave it empty, which is yes) is used. Letter case is matched in the patterns.
    answer=${answer%"${answer##*[!$own_login_blank]}"}
    answer=${answer#"${answer%%[!$own_login_blank]*}"}
    case "$answer" in
      ''|[yY]|[yY][eE][sS]|д|Д|да|Да|дА|ДА) printf 'yes\n'; return 0 ;;
      [nN]|[nN][oO]|н|Н|нет|неТ|нЕт|нЕТ|Нет|НеТ|НЕт|НЕТ) printf 'no\n'; return 0 ;;
    esac
    say "Ответьте y (да) или n (нет)." "Answer y (yes) or n (no)." >&2
  done
  printf 'no\n'
}

# finish_pairing stores what a successful pairing leaves on the computer (the address and the executor set) and switches the
# program to run in the background. The manual enroll and the one-command connect end the same way (D-177).
finish_pairing() {
  orch=$1; executor=$2; own_login=$3
  ( umask 077; printf '%s\n' "$orch" > "$computer_dir/orch-url" && printf '%s\n' "$executor" > "$computer_dir/executor" ) \
    || die "не удалось записать файлы подключения в $computer_dir. Запустите «$bin_dir/breans connect» ещё раз." "could not write the pairing files in $computer_dir. Run \"$bin_dir/breans connect\" again."
  # The record of a connection request is dropped only now that the pairing files are saved: until then the same request can be
  # followed again, and the server says that this very computer is already enrolled (D-177).
  rm -f "$computer_dir/install-request"
  # The program runs in the background from now on (IMPL-077 G11): autostart is switched on here instead of asking the owner
  # to keep a window with start open. A computer without a user service manager keeps the window as the fallback.
  if [ "$own_login" = no ] && has_cli_executor "$executor"; then
    say "Вход в Claude/Codex не используется, пока вы не подтвердите его на странице «Breans — My Computer»." \
      "Your sign-in in Claude/Codex is not used until you confirm it on the page \"Breans — My Computer\"."
  fi
  if autostart_out=$( (autostart on) 2>&1 ); then
    say "Компьютер подключён и будет работать в фоне после входа в систему. Окно можно закрыть. Команды: breans status, breans stop, breans autostart off." \
      "The computer is connected and will run in the background after sign-in. You can close this window. Commands: breans status, breans stop, breans autostart off."
  else
    say "Компьютер подключён, но автозапуск включить не удалось: $autostart_out. Запустите программу в этом окне: $bin_dir/breans start" \
      "The computer is connected, but autostart could not be switched on: $autostart_out. Run the program in this window: $bin_dir/breans start"
  fi
}

enroll() {
  # --use-my-login is the owner's consent written in the command itself (D-165 item 1, review r4-computer U01): the command the page
  # gives for SSH carries it visibly, since a command over ssh -T has no terminal to ask in. Without it and without a terminal the
  # answer is no, and the page «Breans — My Computer» asks for the confirmation.
  use_my_login=
  for arg in "$@"; do
    case "$arg" in
      --use-my-login) use_my_login=yes ;;
      *) die "неизвестный параметр enroll: $arg" "unknown enroll option: $arg" ;;
    esac
  done
  [ -f "$computer_dir/identity.json" ] || die "сначала выполните команду установки со страницы «Breans — My Computer»." "run the install command from the page \"Breans — My Computer\" first."
  if [ -t 0 ]; then
    # The code carries a one-use token: it is read without echo, so it never stays on the screen (review r1-computer F13).
    # The code is read only once the terminal state is saved and the echo is off (review r2-computer R07): a terminal that
    # refuses either never gets the promise of hidden input, and the code is not read at all.
    tty_saved=$(stty -g 2>/dev/null) || tty_saved=
    [ -n "$tty_saved" ] || die "не удалось скрыть ввод кода в этом терминале, код не прочитан. Запустите команду в обычном окне терминала." \
      "could not hide the input of the code in this terminal, the code was not read. Run the command in an ordinary terminal window."
    trap 'stty "$tty_saved" 2>/dev/null; exit 130' INT TERM
    if ! stty -echo 2>/dev/null; then
      stty "$tty_saved" 2>/dev/null || true
      trap - INT TERM
      die "не удалось скрыть ввод кода в этом терминале, код не прочитан. Запустите команду в обычном окне терминала." \
        "could not hide the input of the code in this terminal, the code was not read. Run the command in an ordinary terminal window."
    fi
    say "Вставьте код подключения со страницы и нажмите Enter (ввод не отображается):" "Paste the connection code from the page and press Enter (the input is not shown):" >&2
    IFS= read -r code || true
    stty "$tty_saved" 2>/dev/null || true
    trap - INT TERM
    printf '\n' >&2
  else
    IFS= read -r code || true
  fi
  code=$(printf '%s' "$code" | tr -d '[:space:]')
  case "$code" in at1.*) ;; *) die "это не код подключения. Скопируйте его со страницы целиком." "this is not a connection code. Copy it from the page as a whole." ;; esac
  payload=$(decode_base64 "${code#at1.}") || die "код подключения повреждён. Скопируйте его ещё раз." "the connection code is damaged. Copy it again."
  orch=$(printf '%s\n' "$payload" | sed -n '1p')
  executor=$(printf '%s\n' "$payload" | sed -n '2p')
  # The second line names the executor, or the set of executors (codex,claude) the computer is approved for (IMPL-067 B7b).
  # An empty line or "none" is a computer connected with its program alone: the owner adds the providers later on the page
  # "Breans — My Computer", and the program reads them from the server at each start (D-173).
  [ -n "$executor" ] || executor=none
  valid_executors "$executor" || die "в коде подключения нет исполнителя. Получите новый код." "the code has no executor. Get a new code."
  if [ -z "$orch" ]; then
    printf '%s ' "$(say 'Адрес подключения (его сообщит администратор):' 'Connection address (your administrator will tell you):')" >&2
    IFS= read -r orch </dev/tty || die "нужен адрес подключения." "the connection address is required."
  fi
  valid_url "$orch" || die "адрес подключения выглядит неверно." "the connection address looks wrong."
  # D-165 item 1: the one confirmation that the program uses the sign-in in Claude and Codex already on this computer, sent with the
  # pairing so the server keeps it with the connection. The flag in the command answers yes; a terminal is asked; otherwise (ssh -T,
  # a script) there is no answer, which is no. A «no» is confirmed later on the page «Breans — My Computer».
  # A computer connected without a CLI provider has no terminal sign-in to use.
  # The same applies to a computer connected with its program alone (D-173).
  if ! has_cli_executor "$executor"; then
    own_login=no
  elif [ "$use_my_login" = yes ]; then
    own_login=yes
  elif [ -t 0 ]; then
    own_login=$(own_login_answer)
  else
    own_login=no
  fi
  # The approval goes to hostpair on its stdin, never to a file on disk (review r1-computer F13).
  if ! out=$(printf '%s\n' "$payload" | sed -n '3,$p' | with_identity env HOST_ORCH_URL="$orch" "$prog_dir/hostpair" -action enroll -own-login "$own_login" -key-root "$computer_dir/machine" -challenge-file - 2>&1); then
    die "подключение не удалось: $out. Код одноразовый и действует 3 минуты — получите новый на странице." \
      "pairing failed: $out. The code works once, for 3 minutes — get a new one on the page."
  fi
  finish_pairing "$orch" "$executor" "$own_login"
}

# connect connects this computer with one command and a confirmation in the browser (D-177). The page issues a one-use install
# token and puts it into the install command (BREANS_CONNECT, with the machine address in BREANS_ORCH); the token
# starts a request that the signed-in owner confirms in the page by comparing the code printed here. The program then takes its
# pairing approval by itself and enrolls: no line is copied back and forth. The token reaches hostpair on its stdin, so it is
# on no command line, and it is dropped from the environment at once. The computer is connected with its program alone; the
# providers are chosen later on the page "Breans — My Computer". enroll stays as the manual way for a place without a browser.
finish_replacement() {
  saved_executor=$(cat "$computer_dir/executor")
  valid_executors "$saved_executor" || die "Повреждён список исполнителей." "Invalid provider list."
  tmp=$(mktemp "$computer_dir/.identity.XXXXXXXX") || exit 1
  cp "$computer_dir/identity.next" "$tmp"
  mv "$tmp" "$computer_dir/identity.json"
  rm -f "$computer_dir/vault.key" "$computer_dir/machine/machine-key.json" "$computer_dir/identity.next"
  finish_pairing "$orch" "$saved_executor" keep
}

connect() {
  token=${BREANS_CONNECT:-}
  orch=${BREANS_ORCH:-}
  unset BREANS_CONNECT BREANS_ORCH
  [ -f "$computer_dir/identity.json" ] || die "сначала выполните команду установки со страницы «Breans — My Computer»." "run the install command from the page \"Breans — My Computer\" first."
  if [ -f "$computer_dir/vault.key" ]; then
    [ -f "$computer_dir/identity.next" ] || die "Сначала выполните breans secure." "Run breans secure first."
    stop_local keep
  fi
  if [ -f "$computer_dir/identity.next" ]; then
    existing=$(cat "$computer_dir/orch-url")
    valid_url "$existing" || die "Неверный адрес сервера." "Invalid server address."
    if with_identity env HOST_ORCH_URL="$existing" "$prog_dir/hostpair" -action resume -key-root "$computer_dir/machine" </dev/null >/dev/null 2>&1; then
      orch=$existing
      finish_replacement
      return
    fi
  fi
  if [ -z "$token" ] && [ -f "$computer_dir/install-request" ]; then
    # A request this computer started earlier and did not finish (the window was closed, the answer of the enrollment was lost):
    # it is followed again with the same key; the server says whether the computer is already enrolled (D-177).
    { IFS=' ' read -r orch request_id; } < "$computer_dir/install-request" || true
    case "$request_id" in ''|*[!A-Za-z0-9-]*) die "запись о незавершённом подключении повреждена. Получите новую команду на странице." "the record of the unfinished connection is damaged. Get a new command on the page." ;; esac
    valid_url "$orch" || die "запись о незавершённом подключении повреждена. Получите новую команду на странице." "the record of the unfinished connection is damaged. Get a new command on the page."
    say "Продолжаем начатое подключение…" "Continuing the connection that was started…"
  else
    case "$token" in
      ci1.?*) ;;
      *) die "в команде нет кода подключения. Скопируйте команду со страницы «Breans — My Computer» целиком." "the command carries no connection token. Copy the whole command from the page \"Breans — My Computer\"." ;;
    esac
    case "$token" in *[!A-Za-z0-9._-]*) die "код подключения в команде повреждён. Скопируйте команду ещё раз." "the connection token in the command is damaged. Copy the command again." ;; esac
    valid_url "$orch" || die "адрес подключения в команде выглядит неверно. Скопируйте команду со страницы ещё раз." "the connection address in the command looks wrong. Copy the command from the page again."
    if [ -f "$computer_dir/identity.next" ] && [ "$orch" != "$(cat "$computer_dir/orch-url")" ]; then
      die "Адрес сервера изменился." "The server address has changed."
    fi
    if ! started=$(printf '%s\n' "$token" | with_identity env HOST_ORCH_URL="$orch" "$prog_dir/hostpair" -action install-start -key-root "$computer_dir/machine" -challenge-file - 2>&1); then
      die "запрос на подключение не принят: $started. Команда действует 5 минут и один раз — получите новую на странице." \
        "the connection request was not accepted: $started. The command works once, for 5 minutes — get a new one on the page."
    fi
    request_id=$(printf '%s\n' "$started" | sed -n 's/.*"id":"\([A-Za-z0-9-]*\)".*/\1/p')
    user_code=$(printf '%s\n' "$started" | sed -n 's/.*"userCode":"\([A-Z0-9-]*\)".*/\1/p')
    [ -n "$request_id" ] && [ -n "$user_code" ] || die "неожиданный ответ сервера на запрос подключения." "unexpected answer of the server to the connection request."

    ( umask 077; printf '%s %s\n' "$orch" "$request_id" > "$computer_dir/install-request" )
    say "" ""
    say "Код этого компьютера: $user_code" "The code of this computer: $user_code"
  fi
  say "Введите код и подтвердите подключение в браузере. После подтверждения программа запустится в фоне при этом и следующих входах в систему. Ждём до 5 минут…" \
    "Enter the code and confirm pairing in the browser. Confirming starts the program in the background now and at future sign-ins. Waiting up to 5 minutes…"
  if [ -f "$computer_dir/identity.next" ] && [ "$orch" != "$(cat "$computer_dir/orch-url")" ]; then
    die "Адрес сервера изменился." "The server address has changed."
  fi
  if ! out=$(with_identity env HOST_ORCH_URL="$orch" "$prog_dir/hostpair" -action install-wait -install-id "$request_id" -key-root "$computer_dir/machine" 2>&1 </dev/null); then
    case "$out" in *expired*) rm -f "$computer_dir/install-request" ;; esac
    die "подключение не завершено: $out. Запустите «$bin_dir/breans connect» ещё раз или получите новую команду на странице." "the connection was not completed: $out. Run \"$bin_dir/breans connect\" again or get a new command on the page."
  fi
  if [ -f "$computer_dir/identity.next" ]; then
    finish_replacement
  else
    finish_pairing "$orch" none no
  fi
}

# valid_executors succeeds for one executor or a set of them separated by commas: codex and claude, or an API provider, each at most once, and for
# "none", a computer that runs no provider yet (D-173).
valid_executors() {
  [ "$1" = none ] && return 0
  case "$1" in ''|,*|*,|*,,*|*[!a-z,]*) return 1 ;; esac
  case_seen=,
  case_list=$1,
  while [ -n "$case_list" ]; do
    case_executor=${case_list%%,*}
    case_list=${case_list#*,}
    case "$case_executor" in codex|claude|gemini|deepseek) ;; *) return 1 ;; esac
    case "$case_seen" in *,"$case_executor",*) return 1 ;; esac
    case_seen=$case_seen$case_executor,
  done
  return 0
}

has_cli_executor() {
  case ",$1," in *,codex,*|*,claude,*) return 0 ;; *) return 1 ;; esac
}

# run_executors prints the executors the worker runs: the set the computer was connected for, or the part of it the owner
# chose with BREANS_EXECUTORS (HOST_PERSONAL_EXECUTOR is read the same way), for example codex,claude. The Orchestrator
# refuses the registration of the whole computer when it announces an executor outside the connected set, so an executor the
# computer was not connected for is left out with a warning instead: the computer keeps working with the others. Adding a
# provider needs no new connection code: the server's approved set is what runs (approved_executors).
run_executors() {
  connected=$1
  wanted=${BREANS_EXECUTORS:-${HOST_PERSONAL_EXECUTOR:-}}
  if [ -z "$wanted" ] || [ "$connected" = none ]; then printf '%s\n' "$connected"; return 0; fi
  old_ifs=$IFS; IFS=,
  for e in $wanted; do
    case "$e" in
      codex|claude|gemini|deepseek) ;;
      *) say "Предупреждение: исполнитель «${e}» неизвестен (codex, claude, gemini или deepseek) и пропущен." "Warning: the executor \"$e\" is unknown (codex, claude, gemini or deepseek) and is left out." >&2; continue ;;
    esac
    case ",$connected," in
      *",$e,"*) ;;
      *) say "Предупреждение: компьютер подключён только для $connected; $e пропущен. Добавьте $e в настройках компьютера в Breans." \
           "Warning: the computer is connected for $connected only; $e is left out. Add $e in the computer settings in Breans." >&2 ;;
    esac
  done
  # The kept executors follow the order of the connected set, whose first one is the executor of the computer's scope.
  kept=
  for e in $connected; do
    case ",$wanted," in *",$e,"*) kept=${kept:+$kept,}$e ;; esac
  done
  IFS=$old_ifs
  if [ -z "$kept" ]; then
    say "Предупреждение: из выбранных исполнителей ни один не подключён; работают подключённые: $connected." "Warning: none of the chosen executors is connected; the connected ones run: $connected." >&2
    kept=$connected
  fi
  printf '%s\n' "$kept"
}

# approved_executors prints the providers this computer is approved for now: the answer of the server (hostworker -action scope,
# signed with the computer's key), kept in $computer_dir/executor for a start without a network. The owner adds or removes a
# provider on the page "Breans — My Computer" without a new pairing (D-173). The running program reads the same answer by itself about
# once a minute and, when the set changed, ends with status 75 once no accepted work runs: the shim then starts it again and
# this function takes the new set (IMPL-077 G40, hostworker.ScopeWatch), so the owner runs no command; breans restart
# stays as the manual way for a program that predates it. A server that cannot be reached or an answer that is not a set
# keeps the last known set.
approved_executors() {
  known=$1
  if fresh=$(with_identity env HOST_ORCH_URL="$(cat "$computer_dir/orch-url")" HOST_STATE_ROOT="$computer_dir/state" HOST_PERSONAL_KEY_ROOT="$computer_dir/machine" HOST_PERSONAL_EXECUTOR=none HOST_FAKE="${BREANS_FAKE:-false}" "$prog_dir/hostworker" -action scope 2>/dev/null) && valid_executors "$fresh"; then
    if [ "$fresh" != "$known" ]; then
      ( umask 077; printf '%s\n' "$fresh" > "$computer_dir/executor.tmp" && mv -f "$computer_dir/executor.tmp" "$computer_dir/executor" ) || true
      say "Провайдеры компьютера изменены на странице «Breans — My Computer»: $fresh." "The providers of the computer were changed on the page \"Breans — My Computer\": $fresh." >&2
    fi
    printf '%s\n' "$fresh"
    return 0
  fi
  say "Предупреждение: не удалось узнать у сервера провайдеров компьютера; используются последние известные: $known." \
    "Warning: could not read the providers of the computer from the server; the last known ones are used: $known." >&2
  printf '%s\n' "$known"
}

worker_env_and_exec() {
  [ -f "$computer_dir/orch-url" ] || die "компьютер ещё не подключён. Выполните: $bin_dir/breans enroll" "the computer is not connected yet. Run: $bin_dir/breans enroll"
  restore_claude_executable
  connected=$(cat "$computer_dir/executor")
  valid_executors "$connected" || die "в $computer_dir/executor неверный исполнитель. Подключите компьютер заново: $bin_dir/breans enroll" \
    "$computer_dir/executor names no valid executor. Connect the computer again: $bin_dir/breans enroll"
  connected=$(approved_executors "$connected")
  executor=$(run_executors "$connected")
  [ "$connected" != none ] || say "Компьютер подключён без провайдеров: он ничего не выполняет, пока вы не добавите провайдера на странице «Breans — My Computer»." \
    "The computer is connected with no provider: it runs nothing until you add a provider on the page \"Breans — My Computer\"." >&2
  old_ifs=$IFS; IFS=,
  for e in $executor; do
    [ "$e" != none ] || continue
    case "$e" in
      claude) cli=${HOST_CLAUDE_BIN:-claude} ;;
      codex) cli=${HOST_CODEX_BIN:-codex} ;;
      gemini|deepseek) continue ;;
    esac
    command -v "$cli" >/dev/null 2>&1 || say "Предупреждение: программа $cli не найдена. Установите её и войдите в аккаунт, иначе задачи $e не выполнятся." \
      "Warning: the $cli program was not found. Install it and sign in, or the tasks of $e will not run." >&2
  done
  IFS=$old_ifs
  unset HOST_ORCH_KEY HOST_ATTACHMENT_FETCH_KEY HOST_PROVIDER_VAULT_PREVIOUS_KEYS
  HOST_ORCH_URL=$(cat "$computer_dir/orch-url")
  # BREANS_FAKE=true runs the answering stand-in instead of a model program; it is for trying the connection and calls no provider.
  HOST_FAKE=${BREANS_FAKE:-false}
  HOST_STATE_ROOT=$computer_dir/state
  HOST_PERSONAL_KEY_ROOT=$computer_dir/machine
  HOST_PERSONAL_EXECUTOR=$executor
  export HOST_ORCH_URL HOST_FAKE HOST_STATE_ROOT HOST_PERSONAL_KEY_ROOT HOST_PERSONAL_EXECUTOR
  # Work sessions (terminal from a personal chat with an agent) run the real program on this computer
  # as you, with your existing sign-in; BREANS_WORK_SESSIONS=false turns them off.
  HOST_WORK_SESSIONS=${BREANS_WORK_SESSIONS:-true}
  HOST_WORK_SESSIONS_REAL=$HOST_WORK_SESSIONS
  export HOST_WORK_SESSIONS HOST_WORK_SESSIONS_REAL
  if [ "$HOST_WORK_SESSIONS" = true ] && ! command -v tmux >/dev/null 2>&1; then
    say "Предупреждение: tmux не найден — рабочие сессии с терминалом недоступны. Установите tmux (macOS: brew install tmux)." \
      "Warning: tmux was not found — terminal work sessions are unavailable. Install tmux (macOS: brew install tmux)." >&2
  fi
  if [ -n "${BREANS_HEALTH_ADDR:-}" ]; then HOST_HEALTH_ADDR=$BREANS_HEALTH_ADDR; export HOST_HEALTH_ADDR; fi
  # With Work on, the worker runs the work core of its own release beside itself and stops it with itself (-workcore), and
  # the computer is ready to run Work with the cooperation (-workcoop, R-008): the worker announces the cooperation protocol
  # only while the core is verified and live. The emergency switch of the platform outranks it and the switch of one work
  # chooses the cooperation for that work. The
  # work data stays in the standard folder of the work core (~/.breans/workcore, or WORKCORE_DATA_DIR when the owner set
  # it), the folder that every worker denies to model turns, the releases before this one included: a rollback keeps it
  # denied. This script never chooses another folder. Without Work nothing changes.
  set --
  if work_on; then
    set -- -workcore -workcoop
    [ -x "$prog_dir/workcore" ] || say "Предупреждение: в этой версии программы нет локального ядра Work; оно придёт со следующим обновлением (или сразу — повторите команду установки)." \
      "Warning: this version of the program has no local Work core; it comes with the next update (or at once: run the install command again)." >&2
  fi
  say "Компьютер принимает ваши задачи, пока это окно открыто. Остановить: Ctrl+C." "The computer takes your tasks while this window is open. Stop with Ctrl+C."
  exec "$prog_dir/hostworker" "$@"
}

# work_on succeeds when the owner turned Work on for this computer (breans work on).
work_on() {
  [ -f "$computer_dir/work" ] && [ "$(cat "$computer_dir/work")" = on ]
}

# work turns the local Work core, and with it the readiness of this computer for the cooperation, on or off. The choice is kept in the computer's folder, so autostart keeps it too; it
# takes effect at the next start of the worker. Turning it off keeps the work data. The messages name the data folder as
# the worker computes it (config.LoadWorkCoreDataDir): WORKCORE_DATA_DIR when it is set, or ~/.breans/workcore.
work() {
  data=${WORKCORE_DATA_DIR:-$HOME/.breans/workcore}
  [ -d "$computer_dir" ] || die "компьютер ещё не подготовлен. Выполните команду установки со страницы «Breans — My Computer»." \
    "this computer is not prepared yet. Run the install command from the page \"Breans — My Computer\"."
  case "${1:-}" in
    on|off) ;;
    *) die "используйте: breans work on|off" "use: breans work on|off" ;;
  esac
  ( umask 077; printf '%s\n' "$1" > "$computer_dir/work.tmp" && mv -f "$computer_dir/work.tmp" "$computer_dir/work" ) \
    || die "не удалось записать выбор в $computer_dir." "could not record the choice in $computer_dir."
  if [ "$1" = on ]; then
    say "Work включён: локальное ядро работ запускается вместе с исполнителем, компьютер готов к кооперации, данные — в $data. Перезапустите исполнителя: $bin_dir/breans restart (или start в окне)." \
      "Work is on: the local Work core starts with the worker, the computer is ready for the cooperation, its data is in $data. Restart the worker: $bin_dir/breans restart (or start in a window)."
    [ -x "$prog_dir/workcore" ] || say "В этой версии программы ядра ещё нет: оно придёт со следующим обновлением (или сразу — повторите команду установки)." \
      "This version of the program has no Work core yet: it comes with the next update (or at once: run the install command again)."
  else
    say "Work и готовность к кооперации выключены со следующего запуска исполнителя. Данные работ остаются в $data." \
      "Work and the readiness for the cooperation are off from the next start of the worker. The work data stays in $data."
  fi
  # WORKCORE_DATA_DIR of this window reaches only a worker started from a window with it; autostart does not pass it.
  [ -z "${WORKCORE_DATA_DIR:-}" ] || say "Папка задана переменной WORKCORE_DATA_DIR этого окна: исполнитель из автозапуска её не видит и берёт ~/.breans/workcore." \
    "The folder comes from WORKCORE_DATA_DIR of this window: a worker started by autostart does not see it and takes ~/.breans/workcore."
}

# workcore_command runs one command of the local Work core (folder, works, state, ...); the command talks to the running
# core through its socket in the standard data folder. Nothing runs before the program has checked the work core of its
# own version against the signed release of that version (hostworker -action verify-workcore); only the path that the
# check prints is executed, never current/workcore itself.
workcore_command() {
  [ -x "$prog_dir/hostworker" ] || die "программа не установлена: запустите команду установки со страницы «Breans — My Computer»." \
    "the program is not installed: run the install command from the page \"Breans — My Computer\"."
  core=$("$prog_dir/hostworker" -action verify-workcore -home "$home_dir") \
    || die "локальное ядро Work этой версии не прошло проверку по подписанному выпуску и не запущено (причина выше)." \
      "the local Work core of this version did not pass the check against the signed release and was not run (the reason is above)."
  case $core in
    /*) ;;
    *) die "проверка ядра Work вернула неожиданный ответ." "the check of the Work core gave an unexpected answer." ;;
  esac
  exec "$core" "$@"
}

# folders shows and changes the folders the personal assistant may read (D-223). The list lies in the data of the Work core, and only a person
# in a terminal or in the window of the choice changes it.
folders() {
  case "${1:-list}" in
    list) workcore_command file folders ;;
    allow|write|readonly|forget)
      { [ "$#" -eq 2 ] && [ -n "$2" ]; } || die "используйте: breans folders | breans folders allow ПУТЬ | breans folders write ИМЯ | breans folders readonly ИМЯ | breans folders forget ИМЯ" \
        "use: breans folders | breans folders allow PATH | breans folders write NAME | breans folders readonly NAME | breans folders forget NAME"
      workcore_command file "$1" "$2" ;;
    *) die "используйте: breans folders | breans folders allow ПУТЬ | breans folders write ИМЯ | breans folders readonly ИМЯ | breans folders forget ИМЯ" \
      "use: breans folders | breans folders allow PATH | breans folders write NAME | breans folders readonly NAME | breans folders forget NAME" ;;
  esac
}

# start execs the worker in this process, so that a signal from the shim reaches the worker itself.
start() {
  # A recovered switch or deployed older updater can leave an earlier shim.
  # Refresh it before the worker can confirm this release and prune its ancestor.
  if [ "${BREANS_SHIM:-}" = 1 ] && [ "${BREANS_SHIM_TRACKED:-}" != 1 ]; then
    track_legacy_shim
  fi
  if [ "${BREANS_SHIM:-}" = 1 ] && ! cmp -s "$bin_dir/breans" "$prog_dir/shim.sh"; then
    "$prog_dir/hostworker" -action refresh-launcher -home "$home_dir" || die \
      "Не удалось обновить команду запуска. Повторите запуск или установите проверенный выпуск." \
      "The launcher could not be refreshed. Try another start or install a verified release."
  fi
  identity_env
  worker_env_and_exec
}

xml_escape() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }

# Carry the owner's provider folders and selected Claude executable into the service.
# Refuse control characters so a unit or plist represents exactly what the owner entered.
provider_env_names="CODEX_HOME CLAUDE_CONFIG_DIR HOST_CLAUDE_BIN"

restore_claude_executable() {
  profile_file=$computer_dir/claude-executable
  if [ "${HOST_CLAUDE_BIN+x}" != x ] && [ -f "$profile_file" ]; then
    HOST_CLAUDE_BIN=$(cat "$profile_file")
    export HOST_CLAUDE_BIN
  fi
}

remember_claude_executable() (
  [ "${HOST_CLAUDE_BIN+x}" = x ] || exit 0
  umask 077
  tmp=$(mktemp "$computer_dir/.claude-executable.XXXXXX")
  trap 'rm -f "$tmp"' EXIT
  printf '%s\n' "$HOST_CLAUDE_BIN" > "$tmp"
  mv -f "$tmp" "$computer_dir/claude-executable"
)

provider_env_value() {
  eval "v=\${$1:-}"
  printf '%s' "$v"
}

# check_provider_env stops autostart when a provider setting holds a control character.
check_provider_env() {
  for name in $provider_env_names; do
    v=$(provider_env_value "$name"; printf x)
    v=${v%x}
    case "$v" in
      *[[:cntrl:]]*) die "в $name есть управляющий символ (перевод строки или подобный) — служба не может передать это значение точно. Исправьте $name и повторите." \
        "$name contains a control character (a line break or alike) — the service cannot pass this value exactly. Fix $name and try again." ;;
    esac
  done
}

# plist_provider_env prints the launchd keys of the provider settings that are set.
plist_provider_env() {
  for name in $provider_env_names; do
    v=$(provider_env_value "$name")
    [ -z "$v" ] || printf '<key>%s</key><string>%s</string>' "$name" "$(xml_escape "$v")"
  done
}

# unit_provider_env prints the systemd Environment lines of the provider config folders that are set; a backslash, a
# quote and a percent sign are escaped the way systemd reads a quoted assignment.
unit_provider_env() {
  for name in $provider_env_names; do
    v=$(provider_env_value "$name")
    [ -z "$v" ] || printf 'Environment="%s=%s"\n' "$name" "$(printf '%s' "$v" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' -e 's/%/%%/g')"
  done
}

# launchd_job_xml LABEL PROGRAM LOGDIR prints the launchd job of the worker: PROGRAM start, its log in LOGDIR, the PATH and the
# provider folders of the owner, and KeepAlive, so that a stopped worker starts again.
launchd_job_xml() {
cat <<PLIST
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
<key>Label</key><string>$1</string>
<key>ProgramArguments</key><array><string>$(xml_escape "$2")</string><string>start</string></array>
<key>EnvironmentVariables</key><dict><key>PATH</key><string>$(xml_escape "$PATH")</string><key>HOME</key><string>$(xml_escape "$HOME")</string>$(plist_provider_env)</dict>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><true/>
<key>ThrottleInterval</key><integer>30</integer>
<key>StandardOutPath</key><string>$(xml_escape "$3")/worker.log</string>
<key>StandardErrorPath</key><string>$(xml_escape "$3")/worker.log</string>
</dict></plist>
PLIST
}

# write_launchd_job PLIST LABEL PROGRAM LOGDIR writes the job through a temporary file, so that a half-written job is never read.
write_launchd_job() {
  mkdir -p "$(dirname "$1")"
  launchd_job_xml "$2" "$3" "$4" > "$1.tmp"
  mv -f "$1.tmp" "$1"
}

# systemd_unit_text PROGRAM prints the user service of the worker.
systemd_unit_text() {
cat <<UNIT
[Unit]
Description=Breans — My Computer worker
After=network-online.target

[Service]
ExecStart="$1" start
Environment="PATH=$PATH"
$(unit_provider_env)
Restart=always
RestartSec=30

[Install]
WantedBy=default.target
UNIT
}

# write_systemd_unit DIR PROGRAM writes the user service into DIR through a temporary file.
# KillMode is left at its default (control-group): a crash of the worker stops its model processes, and the
# terminal sessions survive because tmux runs in its own scope (IMPL-059 B15, Opus r3).
write_systemd_unit() {
  mkdir -p "$1"
  systemd_unit_text "$2" > "$1/$unit_name.tmp"
  mv -f "$1/$unit_name.tmp" "$1/$unit_name"
}

autostart() {
  if [ "${1:-}" = off ]; then
    stop_service off
    if [ "$service_phase" != unknown ]; then
      say "Автозапуск выключен." "Autostart is off."
    fi
    return
  fi
  case "$(uname -s)" in
    Darwin)
      plist=$HOME/Library/LaunchAgents/$label.plist
      case "${1:-}" in
        on|refresh)
          [ -f "$computer_dir/orch-url" ] || die "сначала подключите компьютер: $bin_dir/breans enroll" "connect the computer first: $bin_dir/breans enroll"
          restore_claude_executable
          check_provider_env
          remember_claude_executable
          write_launchd_job "$plist" "$label" "$bin_dir/breans" "$computer_dir"
          if [ "${1:-}" = refresh ]; then
            say "Определение автозапуска обновлено; служба не перезапущена." "The autostart definition is updated; the service was not restarted."
          else
            launchctl bootout "gui/$(id -u)/$label" >/dev/null 2>&1 || true
            launchctl bootstrap "gui/$(id -u)" "$plist"
            say "Готово: исполнитель будет запускаться при входе в систему. Журнал: $computer_dir/worker.log" "Done: the worker will start when you sign in. Log: $computer_dir/worker.log"
          fi ;;
        *) die "используйте: breans autostart on|off" "use: breans autostart on|off" ;;
      esac ;;
    Linux)
      unit_dir=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user
      case "${1:-}" in
        on|refresh)
          [ -f "$computer_dir/orch-url" ] || die "сначала подключите компьютер: $bin_dir/breans enroll" "connect the computer first: $bin_dir/breans enroll"
          restore_claude_executable
          check_provider_env
          remember_claude_executable
          write_systemd_unit "$unit_dir" "$bin_dir/breans"
          if [ "${1:-}" = refresh ]; then
            systemctl --user daemon-reload >/dev/null 2>&1 || true
            say "Определение службы обновлено; служба не перезапущена." "The service definition is updated; the service was not restarted."
          else
            systemctl --user daemon-reload
            systemctl --user enable --now "$unit_name"
            say "Готово: исполнитель будет запускаться при входе в систему. Журнал: journalctl --user -u $unit_name" "Done: the worker will start when you sign in. Log: journalctl --user -u $unit_name"
          fi ;;
        *) die "используйте: breans autostart on|off" "use: breans autostart on|off" ;;
      esac ;;
    *) die "поддерживаются macOS и Linux." "only macOS and Linux are supported." ;;
  esac
}

owned_file() { [ -f "$1" ] && [ ! -L "$1" ] && [ -O "$1" ]; }
owned_dir() { [ -d "$1" ] && [ ! -L "$1" ] && [ -O "$1" ]; }

# Capture only the local service's state and executable definition. A job of the
# same name from another home must never be stopped or removed by this program.
service_snapshot() {
  os=$(uname -s)
  service_phase=unknown
  service_owned=yes
  service_enabled=unknown
  case "$os" in
    Darwin)
      service_file=$HOME/Library/LaunchAgents/$label.plist
      service_target=gui/$(id -u)/$label
      expected="<key>ProgramArguments</key><array><string>$(xml_escape "$bin_dir/breans")</string><string>start</string></array>"
      service_enabled=no
      if [ -e "$service_file" ] || [ -L "$service_file" ]; then
        if owned_dir "$(dirname "$service_file")" && owned_file "$service_file" &&
            grep -Fxq "$expected" "$service_file" && [ "$(grep -c '<key>ProgramArguments</key>' "$service_file")" = 1 ]; then
          service_enabled=yes
        else
          service_owned=no
        fi
      fi
      if service_info=$(LC_ALL=C launchctl print "$service_target" 2>&1); then
        service_phase=loaded
        service_path=$(printf '%s\n' "$service_info" | sed -n 's/^[[:space:]]*path = //p')
        [ "$service_path" = "$service_file" ] && [ "$service_enabled" = yes ] || service_owned=no
      elif printf '%s\n' "$service_info" | grep -Eq 'Could not find (service|domain)'; then
        service_phase=inactive
      fi ;;
    Linux)
      service_file=${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/$unit_name
      expected="ExecStart=\"$bin_dir/breans\" start"
      if [ -e "$service_file" ] || [ -L "$service_file" ]; then
        owned_dir "$(dirname "$service_file")" && owned_file "$service_file" &&
          grep -Fxq "$expected" "$service_file" && [ "$(grep -Ec '^[[:space:]]*ExecStart=' "$service_file")" = 1 ] ||
          service_owned=no
      fi
      if service_info=$(systemctl --user show --property=ActiveState --property=FragmentPath --property=DropInPaths "$unit_name" 2>/dev/null); then
        [ -z "$(printf '%s\n' "$service_info" | sed -n 's/^DropInPaths=//p')" ] || service_owned=no
        service_path=$(printf '%s\n' "$service_info" | sed -n 's/^FragmentPath=//p')
        if [ -n "$service_path" ]; then
          [ "$service_path" = "$service_file" ] && owned_file "$service_file" || service_owned=no
        fi
        service_phase=$(printf '%s\n' "$service_info" | sed -n 's/^ActiveState=//p')
        case "$service_phase" in
          active|activating|deactivating|reloading|refreshing)
            [ -n "$service_path" ] || service_owned=no ;;
          failed|inactive) service_phase=inactive ;;
          *) service_phase=unknown ;;
        esac
        enabled=$(systemctl --user is-enabled "$unit_name" 2>/dev/null) || true
        case "$enabled" in
          enabled|enabled-runtime) service_enabled=yes ;;
          disabled|static|not-found|'') service_enabled=no ;;
        esac
      fi ;;
    *) die "поддерживаются macOS и Linux." "only macOS and Linux are supported." ;;
  esac
}

stop_service() {
  service_snapshot
  [ "$service_owned" = yes ] || die "служба $service_file принадлежит другой установке или её назначение неясно." \
    "service $service_file belongs to another installation or its target is unclear."
  if [ "$service_phase" = unknown ]; then
    [ ! -e "$service_file" ] || die "состояние службы неизвестно. Проверьте службу пользователя и повторите команду." \
      "the service state is unknown. Check the user service manager and retry."
    say "Служба недоступна для проверки, определения автозапуска нет." "The service could not be queried and has no local autostart definition."
    return
  fi
  case "$os" in
    Darwin)
      if [ "$service_phase" = loaded ]; then
        launchctl bootout "$service_target"
      fi ;;
    Linux)
      if [ "$1" = off ] && { [ -f "$service_file" ] || [ "$service_enabled" = yes ]; }; then
        systemctl --user disable --now "$unit_name"
      elif [ "$service_phase" != inactive ]; then
        systemctl --user stop "$unit_name"
      fi ;;
  esac
  service_snapshot
  [ "$service_phase" = inactive ] && [ "$service_owned" = yes ] || die \
    "остановка фоновой службы не подтверждена." "the background service could not be confirmed stopped."
  if [ "$1" = off ]; then
    if [ "$os" = Linux ] && [ "$service_enabled" != no ]; then
      die "отключение автозапуска не подтверждено." "the service could not be confirmed disabled."
    fi
    if [ -f "$service_file" ]; then
      rm -f "$service_file"
      if [ "$os" = Linux ]; then systemctl --user daemon-reload; fi
    fi
  fi
}

# Verify the recorded process start time and command before signalling. Old
# foreground launches have no record, so the process scan below refuses removal
# until the old launch has been stopped in its own terminal.
live_shim() {
  owned_file "$1" || return 1
  record_name=${1##*/}
  pid=${record_name#.shim-start.}
  pid=${pid%%.*}
  case "$pid" in ''|*[!0-9]*) return 1 ;; esac
  [ "$pid" -gt 1 ] || return 1
  observed=$(LC_ALL=C ps -ww -p "$pid" -o lstart= -o command=) || return 1
  [ -n "$observed" ] && [ "$observed" = "$(cat "$1")" ]
}

local_worker_processes() {
  processes=$(LC_ALL=C ps -axww -o uid= -o command=) || return 1
  printf '%s\n' "$processes" | BREANS_PROCESS_HOME="$home_dir" awk -v uid="$(id -u)" -v check_shims="${1:-no}" '
    $1 == uid {
      sub(/^[[:space:]]*[0-9]+[[:space:]]+/, "")
      h = ENVIRON["BREANS_PROCESS_HOME"]
      command = $0
      sub(/^(\/bin\/sh|\/usr\/bin\/sh|sh) /, "", command)
      current = h "/current/hostworker"
      legacy = h "/bin/hostworker"
      if (command == current || index(command, current " ") == 1 || command == legacy || index(command, legacy " ") == 1) found = 1
      if (index(command, h "/versions/") == 1 && command ~ /\/hostworker([[:space:]]|$)/) found = 1
      shim = h "/bin/breans start"
      if (check_shims == "yes" && ($0 == shim || $0 == "/bin/sh " shim || $0 == "/usr/bin/sh " shim || $0 == "sh " shim)) found = 1
    }
    END { print found ? "yes" : "no" }
  '
}

track_legacy_shim() {
  case "${PPID:-}" in ''|*[!0-9]*) return 0 ;; esac
  owned_dir "$home_dir/state" || return 0
  parent=$(LC_ALL=C ps -ww -p "$PPID" -o lstart= -o command=) || return 0
  case "$parent" in
    *" /bin/sh $bin_dir/breans start"|*" /usr/bin/sh $bin_dir/breans start"|*" sh $bin_dir/breans start")
      record=$(mktemp "$home_dir/state/.shim-start.$PPID.XXXXXX") || return 0
      if ! printf '%s\n' "$parent" > "$record"; then rm -f "$record"; fi ;;
  esac
}

stop_local() {
  owned_dir "$home_dir/state" || die "каталог состояния установки не распознан." "the installation state directory is unrecognized."
  stop_service "$1"
  for record in "$home_dir"/state/.shim-start.*; do
    if live_shim "$record"; then kill -TERM "$pid" 2>/dev/null || true; fi
  done
  remaining=20
  while :; do
    running=$(local_worker_processes yes) || running=unknown
    for record in "$home_dir"/state/.shim-start.*; do
      if live_shim "$record"; then running=yes; break; fi
    done
    [ "$running" = no ] && return
    [ "$remaining" -gt 0 ] || die \
      "остановка не подтверждена. Завершите прежний запуск командой Ctrl+C в его окне и повторите." \
      "the worker could not be confirmed stopped. End any older foreground start with Ctrl+C in its terminal and try again."
    remaining=$((remaining - 1))
    sleep 1
  done
}

local_release() {
  selected=$(readlink "$prog_dir" 2>/dev/null) || selected=
  case "$selected" in
    versions/*) selected=${selected#versions/} ;;
    *) selected= ;;
  esac
  version_name "$selected" || selected=
}

# Report only closed states and a version name from the local update records.
local_update_state() {
  update_state=none
  update_candidate=
  if ! owned_dir "$home_dir/state"; then
    update_state=unknown
    return
  fi
  for record in pending update-requested retry; do
    path=$home_dir/state/$record
    [ -e "$path" ] || [ -L "$path" ] || continue
    if ! owned_file "$path"; then
      update_state=unknown
    elif [ "$record" = retry ]; then
      update_state=retry
    elif IFS=' ' read -r record_label record_serial _ < "$path" && version_name "$record_label-$record_serial"; then
      update_candidate=$record_label-$record_serial
      case "$record" in
        pending)
          if [ "$update_candidate" = "$selected" ]; then update_state=unconfirmed; else update_state=switch_pending; fi ;;
        update-requested) update_state=waiting ;;
      esac
    else
      update_state=unknown
    fi
    return
  done
}

local_status() {
  local_release
  if [ -n "$selected" ]; then
    say "Выбранный выпуск: $selected" "Selected release: $selected"
  else
    say "Выбранный выпуск не распознан." "The selected release is unrecognized."
  fi
  local_update_state
  case "$update_state" in
    none) say "Ожидающего обновления нет в локальном состоянии." "No update is recorded as pending locally." ;;
    waiting) say "Обновление $update_candidate ждёт освобождения исполнителя." "Update $update_candidate is waiting for the worker to become idle." ;;
    switch_pending) say "Переключение на $update_candidate ожидает завершения. Следующий запуск проверит его." \
      "The switch to $update_candidate is pending. The next launch will check it." ;;
    unconfirmed) say "Запуск выпуска $update_candidate ещё не подтверждён." "Release $update_candidate still awaits startup confirmation." ;;
    retry) say "Записана повторная попытка обновления." "An update retry is recorded." ;;
    unknown) say "Локальное состояние обновления не распознано." "Local update state is unrecognized." ;;
  esac
  if [ -f "$computer_dir/orch-url" ]; then
    say "Подключение сохранено локально. Статус на сервере не запрашивался." "Pairing is stored locally. Server status has not been queried."
  else
    say "Локального подключения нет." "No local pairing is stored."
  fi
  if work_on; then
    say "Work включён в настройках." "Work is enabled in local settings."
  else
    say "Work выключен в настройках." "Work is disabled in local settings."
  fi
  service_snapshot
  if [ "$service_owned" != yes ]; then
    say "Фоновая служба указывает на другую установку или её назначение неясно." "The background service belongs to another installation or its target is unclear."
  else
    say "Фоновая служба: $service_phase. Автозапуск: $service_enabled." "Background service: $service_phase. Autostart: $service_enabled."
  fi
  running=$(local_worker_processes) || running=unknown
  say "Найден локальный процесс исполнителя: $running." "Local worker process found: $running."
  if [ "$os" = Darwin ]; then
    say "Журнал: $computer_dir/worker.log" "Log: $computer_dir/worker.log"
  else
    say "Журнал: journalctl --user -u $unit_name" "Log: journalctl --user -u $unit_name"
  fi
}

diagnostics() {
  [ "$#" -eq 0 ] || { [ "$#" -eq 2 ] && [ "$1" = --save ]; } || die \
    "используйте: breans diagnostics [--save КАТАЛОГ]" "use: breans diagnostics [--save DIRECTORY]"
  local_release
  local_update_state
  service_snapshot
  if [ "$service_owned" != yes ]; then
    service_phase=unknown
    service_enabled=unknown
  fi
  running=$(local_worker_processes) || running=unknown
  case "$(uname -m)" in
    arm64|aarch64) arch=arm64 ;;
    amd64|x86_64) arch=amd64 ;;
    *) arch=unknown ;;
  esac
  report=$(printf '{\n  "schema": 1,\n  "os": "%s",\n  "arch": "%s",\n  "selected_release": "%s",\n  "update": "%s",\n  "autostart": "%s",\n  "service": "%s",\n  "worker_present": "%s"\n}' \
    "$os" "$arch" "${selected:-unknown}" "$update_state" "$service_enabled" "$service_phase" "$running")
  printf '%s\n' "$report"
  [ "$#" -eq 2 ] || return 0
  case "$2" in /*) ;; *) die "укажите полный путь к каталогу." "provide an absolute directory path." ;; esac
  owned_dir "$2" || ambiguous_layout "$2"
  confirm_change "" "Сохранить показанный отчёт в $2? (y/N)" "Save the displayed report in $2? (y/N)" || return 0
  file=$(mktemp "$2/breans-diagnostics.XXXXXX")
  if ! printf '%s\n' "$report" > "$file"; then
    rm -f "$file"
    die "не удалось сохранить отчёт." "could not save the report."
  fi
  say "Отчёт сохранён: $file" "Report saved: $file"
}

# update checks the signed feed now (state/origin names it) and installs a newer release. The program verifies the
# signature with its built-in keys before any file changes. A running worker is not interrupted: the release waits
# for a safe moment, and the command says so.
update() {
  [ -x "$prog_dir/hostworker" ] || die "программа не установлена: запустите команду установки со страницы «Breans — My Computer»." \
    "the program is not installed: run the install command from the page \"Breans — My Computer\"."
  if [ "$#" -eq 0 ]; then
    "$prog_dir/hostworker" -action update -home "$home_dir"
    return
  fi
  [ "$#" -eq 1 ] && [ "$1" = --cli ] || die "Используйте breans update [--cli]" "Use breans update [--cli]"
  outcome=$("$prog_dir/hostworker" -action update -home "$home_dir") || return 1
  printf '%s\n' "$outcome"
  case "$outcome" in
    current\ ?*|waiting\ ?*|installed\ ?*) ;;
    requested\ *) die "Программа ждёт завершения работы. Повторите breans update --cli после переключения." \
      "Update pending. Run breans update --cli after the worker finishes and switches." ;;
    *) die "Обновление программы недоступно. Исполнители оставлены без изменений." \
      "Program update unavailable. The CLI copies have not been changed." ;;
  esac
  # The updater may have switched current. Resolve it once so both installations
  # use the same signed manifest; the worker keeps its own in-flight selection.
  release=$(cd "$prog_dir" && pwd -P) || return 1
  [ "${release##*/}" = "${outcome#* }" ] || die \
    "Активный выпуск изменился. Повторите breans update --cli." \
    "The active release changed. Run breans update --cli again."
  result=0
  for provider in codex claude; do
    if executable=$("$release/hostworker" -action cli-copy -executor "$provider" -home "$home_dir"); then
      "$executable" --version || result=1
    else
      result=1
    fi
  done
  return "$result"
}

# restart stops and starts the worker service. Turns that run now are interrupted; a worker that is not installed as
# a service is started with breans start in a window.
restart() {
  case "$(uname -s)" in
    Darwin)
      launchctl kickstart -k "gui/$(id -u)/$label" >/dev/null 2>&1 \
        || die "автозапуск не включён. Запустите исполнителя в окне: $bin_dir/breans start" \
          "autostart is not on. Start the worker in a window: $bin_dir/breans start" ;;
    Linux)
      systemctl --user restart breans-my-computer-worker.service \
        || die "автозапуск не включён. Запустите исполнителя в окне: $bin_dir/breans start" \
          "autostart is not on. Start the worker in a window: $bin_dir/breans start" ;;
    *) die "поддерживаются macOS и Linux." "only macOS and Linux are supported." ;;
  esac
  say "Исполнитель перезапущен." "The worker has been restarted."
}

confirm_change() {
  [ "$1" != --yes ] || return 0
  printf '%s ' "$(say "$2" "$3")" >&2
  if ! { IFS= read -r answer </dev/tty; } 2>/dev/null; then answer=n; fi
  case "$answer" in
    y|Y|yes|да) return 0 ;;
    *) say "Отменено." "Cancelled."; return 1 ;;
  esac
}

check_consent_option() {
  [ "$#" -eq 0 ] || { [ "$#" -eq 1 ] && [ "$1" = --yes ]; } || die \
    "для явного подтверждения используйте --yes." "use --yes for explicit noninteractive consent."
}

ambiguous_layout() {
  die "назначение $1 неясно. Операция отменена." "the purpose of $1 is unclear. The operation was stopped."
}

# The descriptor is locked by the kernel for the process lifetime, including
# an interrupted command. Never unlink the inode while another caller may use it.
lock_descriptor() {
  if command -v flock >/dev/null 2>&1; then
    flock -n "$1"
  else
    lockf -st 0 "$1"
  fi
}

begin_change() {
  [ ! -L "$home_dir/state" ] || ambiguous_layout "$home_dir/state"
  (umask 077; mkdir -p "$home_dir/state")
  owned_dir "$home_dir/state" || ambiguous_layout "$home_dir/state"
  check_optional_file "$home_dir/state/cli-change.lock"
  previous_umask=$(umask)
  umask 077
  exec 9<>"$home_dir/state/cli-change.lock"
  umask "$previous_umask"
  lock_descriptor 9 || die "другая локальная операция ещё выполняется." "another local operation is still in progress."
}

with_change() (
  begin_change
  [ ! -e "$home_dir/state/uninstall-files" ] || die "сначала завершите breans uninstall." "finish breans uninstall first."
  "$@"
)

begin_removal() {
  umask 077
  begin_change
  check_optional_file "$home_dir/state/removal.lock"
  exec 8<>"$home_dir/state/removal.lock"
  lock_descriptor 8 || die "состояние запуска изменяется. Повторите команду." "the launcher state is changing. Try again."
}

check_optional_file() {
  if [ -e "$1" ] || [ -L "$1" ]; then
    owned_file "$1" || ambiguous_layout "$1"
  fi
}

reset() (
  check_consent_option "$@"
  if [ -f "$computer_dir/machine/variables.sealed" ]; then
    printf '%s\n' 'Reset also deletes the local computer variables.' >&2
  fi
  confirm_change "${1:-}" "Остановить программу, отключить автозапуск и удалить локальный ключ подключения, сохранив входы Telegram и провайдеров для нового подключения? (y/N)" \
    "Stop the program, turn off autostart and delete the local pairing key, retaining Telegram and provider logins for the next pairing? (y/N)" || return 0
  begin_removal
  owned_dir "$computer_dir" || ambiguous_layout "$computer_dir"
  if [ -e "$computer_dir/machine" ] || [ -L "$computer_dir/machine" ]; then
    owned_dir "$computer_dir/machine" || ambiguous_layout "$computer_dir/machine"
  fi
  check_optional_file "$computer_dir/vault.key"
  set -- "$computer_dir/orch-url" "$computer_dir/machine/device-key.json" "$computer_dir/machine/variables.sealed" "$computer_dir/identity.next" "$computer_dir/machine/machine-key.json" "$computer_dir/identity.json" \
    "$computer_dir/identity.json.tmp" "$computer_dir/host-id" "$computer_dir/executor" "$computer_dir/install-request"
  for file do check_optional_file "$file"; done
  stop_local off
  if [ -f "$computer_dir/vault.key" ]; then
    with_identity "$prog_dir/hostpair" -action protect -key-root "$computer_dir/machine" </dev/null || die \
      "Не удалось защитить входы. Прежние ключи сохранены." "Cannot protect local credentials. The old keys were kept."
    rm -f "$computer_dir/vault.key"
  fi
  rm -f "$@"
  say "Локальное подключение сброшено. Чтобы подключить компьютер заново, выполните команду установки. Для отзыва старой регистрации удалите компьютер на странице «Мой компьютер»." \
    "Local pairing was reset. To connect the computer again, run the install command. To revoke the old registration, remove the computer on the My Computer page."
)

version_name() {
  case "$1" in *[!0-9a-f-]*) return 1 ;; esac
  printf '%s\n' "$1" | grep -Eq '^[0-9a-f]{12}-[1-9][0-9]*$'
}

check_release_link() {
  path=$home_dir/$1
  if [ -e "$path" ] || [ -L "$path" ]; then
    [ -L "$path" ] && linked=$(readlink "$path") || ambiguous_layout "$path"
    case "$linked" in
      versions/*) version_name "${linked#versions/}" || ambiguous_layout "$path" ;;
      *) ambiguous_layout "$path" ;;
    esac
  fi
}

release_payload_name() {
  case "$1" in
    hostworker|hostpair|workcore|breans-speech|WORKCORE.md|breans.sh|shim.sh|cli.json|tools.json|release.json|release.json.sig|complete) return 0 ;;
    *[!A-Za-z0-9._-]*) return 1 ;;
  esac
  printf '%s\n' "$1" | LC_ALL=C grep -Eq '^\.(hostworker|hostpair|workcore|breans-speech|WORKCORE\.md|breans\.sh|shim\.sh|cli\.json|tools\.json)\.part-[0-9a-f]{24}$|^\.(release\.json(\.sig)?|complete)\.tmp-[0-9a-f]{24}$'
}

check_versions() {
  for release_path in "$1"/* "$1"/.[!.]* "$1"/..?*; do
    [ -e "$release_path" ] || [ -L "$release_path" ] || continue
    name=${release_path##*/}
    version_name "${name%.partial}" && owned_dir "$release_path" || ambiguous_layout "$release_path"
    if [ "$2" = initial ]; then
      case "$name" in
        *.partial) [ ! -e "$release_path/complete" ] || ambiguous_layout "$release_path/complete" ;;
        *) owned_file "$release_path/release.json" && owned_file "$release_path/release.json.sig" || ambiguous_layout "$release_path" ;;
      esac
      if [ -e "$release_path/complete" ] || [ -L "$release_path/complete" ]; then
        owned_file "$release_path/complete" && [ "$(cat "$release_path/complete")" = "$name" ] || ambiguous_layout "$release_path/complete"
      fi
    fi
    for file in "$release_path"/* "$release_path"/.[!.]* "$release_path"/..?*; do
      [ -e "$file" ] || [ -L "$file" ] || continue
      release_payload_name "${file##*/}" && owned_file "$file" || ambiguous_layout "$file"
    done
  done
}

remove_release_files() (
  cd -P "$1" || exit 1
  [ "$(pwd -P)" = "$1" ] || ambiguous_layout "$1"
  for file in * .[!.]* ..?*; do
    [ -e "$file" ] || [ -L "$file" ] || continue
    if [ "$2" = keep-entry ] && [ "$file" = breans.sh ]; then continue; fi
    release_payload_name "$file" && owned_file "$file" || ambiguous_layout "$1/$file"
    rm -f -- "$file"
  done
)

uninstall() (
  check_consent_option "$@"
  say "Программа удалит дочерние каталоги выпусков из $home_dir/versions, ссылку last-good, команду $bin_dir/breans, своё определение автозапуска и кэш пакетов проектов." \
    "Removal covers the program releases in $home_dir/versions, the last-good link, $bin_dir/breans, its autostart definition and the cache of the packages of the projects."
  say "Сохраняются подключение, ключи, настройки, копии CLI и дополнительных инструментов, журнал, данные WorkCore и папки проектов." \
    "Pairing, keys, settings, CLI and optional tool copies, logs, WorkCore data and project folders are kept."
  confirm_change "${1:-}" "Остановить и удалить эту программу? (y/N)" "Stop and remove this program? (y/N)" || return 0
  data_home=${XDG_DATA_HOME:-$HOME/.local/share}
  case "$data_home" in /*) ;; *) ambiguous_layout "$data_home" ;; esac
  expected_home=$(cd "$data_home" && pwd -P)/breans-my-computer
  [ "$home_dir" = "$expected_home" ] && owned_dir "$home_dir" &&
    owned_dir "$bin_dir" && owned_file "$bin_dir/breans" ||
    ambiguous_layout "$home_dir"
  begin_removal
  check_release_link current
  check_release_link last-good
  local_release
  [ -n "$selected" ] || ambiguous_layout "$prog_dir"
  quarantined=$home_dir/state/uninstall-files
  finish_mark=$home_dir/state/uninstall-finish
  if [ -e "$finish_mark" ] || [ -L "$finish_mark" ]; then
    owned_dir "$finish_mark" || ambiguous_layout "$finish_mark"
  fi
  for record in pending pending-origin update-requested retry; do
    check_optional_file "$home_dir/state/$record"
  done
  if [ -e "$quarantined" ] || [ -L "$quarantined" ]; then
    owned_dir "$quarantined" && [ ! -e "$home_dir/versions" ] || ambiguous_layout "$quarantined"
    check_versions "$quarantined" resume
  else
    owned_dir "$home_dir/versions" && owned_file "$home_dir/versions/$selected/complete" || ambiguous_layout "$home_dir/versions"
    check_versions "$home_dir/versions" initial
    owned_file "$home_dir/versions/$selected/shim.sh" && cmp -s "$bin_dir/breans" "$home_dir/versions/$selected/shim.sh" ||
      die "штатная команда запуска не совпадает с текущим выпуском. Восстановите её проверенным выпуском и повторите." \
        "the stable launcher differs from the selected release. Repair it with a verified release and retry."
    local_update_state
    case "$update_state" in
      switch_pending|unknown) die "сначала завершите переключение подписанного выпуска. Запустите breans start или установите проверенный выпуск." \
        "finish the signed release switch first. Run breans start or install a verified release." ;;
    esac
    stop_local off
    # Pairing commands share our CLI lock. The Go updater also has its own lock
    # (including when it was launched through an earlier stable launcher).
    check_optional_file "$home_dir/state/lock"
    exec 7<>"$home_dir/state/lock"
    lock_descriptor 7 || die "ещё выполняется обновление. Повторите команду." "an update is still in progress. Try again."
    local_update_state
    case "$update_state" in switch_pending|unknown) die \
      "сначала завершите переключение подписанного выпуска." "finish the signed release switch first." ;; esac
    [ "$(readlink "$prog_dir")" = "versions/$selected" ] || die \
      "выбранный выпуск изменился. Повторите команду." "the selected release changed. Try again."
    check_versions "$home_dir/versions" initial
    # Detach all program files in one rename; current continues to record the serial floor.
    mv "$home_dir/versions" "$quarantined"
    sync
  fi
  rm -f "$home_dir/state/pending" "$home_dir/state/pending-origin" \
    "$home_dir/state/update-requested" "$home_dir/state/retry"
  for release_path in "$quarantined"/*; do
    [ -d "$release_path" ] || continue
    if [ "${release_path##*/}" = "$selected" ]; then
      remove_release_files "$release_path" keep-entry
    else
      remove_release_files "$release_path" all
      rmdir "$release_path"
    fi
  done
  rm -f "$home_dir/last-good"
  # The packages of the owner's projects the program keeps outside its home (projectkit: os.UserCacheDir()/Breans/projects).
  case "$(uname -s)" in
    Darwin) project_caches=$HOME/Library/Caches/Breans/projects ;;
    *) project_caches=${XDG_CACHE_HOME:-$HOME/.cache}/Breans/projects ;;
  esac
  if owned_dir "$project_caches"; then
    chmod -R u+w "$project_caches" 2>/dev/null || true
    rm -rf "$project_caches" || say "Не удалось удалить кэш проектов: $project_caches. Удалите эту папку сами." \
      "The cache of the projects was not removed: $project_caches. Remove this folder yourself."
  fi
  # Only the active script and the stable launcher are left. If interrupted
  # after that script disappears, the stable launcher can finish these unlinks.
  [ ! -L "$finish_mark" ] || ambiguous_layout "$finish_mark"
  mkdir -p "$finish_mark"
  sync
  rm -f "$quarantined/$selected/breans.sh"
  rmdir "$quarantined/$selected" "$quarantined"
  sync
  # Keep the dangling current link: the existing Go installer reads its
  # target name as the minimum serial, even if the files have been removed.
  rm -f "$bin_dir/breans"
  say "Программа удалена. Чтобы отозвать регистрацию, удалите компьютер на странице «Мой компьютер». Для выходов из аккаунтов используйте настройки соответствующих сервисов." \
    "The program was removed. To revoke its registration, remove the computer on the My Computer page. Use each service's account settings to sign out."
)

help_commands() {
  say "Использование: breans status | diagnostics [--save КАТАЛОГ] | start | stop | autostart on|off | restart | secure | reset [--yes] | uninstall [--yes] | enroll [--use-my-login] | connect | update [--cli] | passcode reset | work on|off | workcore <команда> | folders [allow ПУТЬ|write ИМЯ|readonly ИМЯ|forget ИМЯ] | devices [allow КОД|forget КОД] | logins list|add|confirm|remove | provider-key gemini|deepseek [--remove] | screen install|prepare|start|status|stop" \
    "Usage: breans status | diagnostics [--save DIRECTORY] | start | stop | autostart on|off | restart | secure | reset [--yes] | uninstall [--yes] | enroll [--use-my-login] | connect | update [--cli] | passcode reset | work on|off | workcore <command> | folders [allow PATH|write NAME|readonly NAME|forget NAME] | devices [allow CODE|forget CODE] | logins list|add|confirm|remove | provider-key gemini|deepseek [--remove] | screen install|prepare|start|status|stop"
  printf '%s\n' '       breans variables [list | set NAME [--kind TYPE] [--purpose TEXT] [--addresses HOST,...|*] | remove NAME]'
}

# passcode_reset loads only this computer's existing identity and makes one signed call.
passcode_reset() {
 [ "${1:-}" = reset ] || die "используйте: breans passcode reset" "use: breans passcode reset"
 [ -x "$prog_dir/hostworker" ] && [ -f "$computer_dir/orch-url" ] || die "компьютер не подключён; код-пароль не сброшен." "the computer is not connected; the passcode was not reset."
 machine_action passcode-reset
}

# devices shows and changes the list of the devices that may open full access to this computer (D-227). The list lies on this computer.
devices() {
 [ -x "$prog_dir/hostworker" ] && [ -f "$computer_dir/orch-url" ] || die "компьютер не подключён." "the computer is not connected."
 machine_action devices -- "$@"
}

# machine_action runs one local action of the program with the identity of this connected computer.
machine_action() {
 (
  identity_env
  HOST_ORCH_URL=$(cat "$computer_dir/orch-url")
  HOST_PERSONAL_KEY_ROOT=$computer_dir/machine
  HOST_STATE_ROOT=$computer_dir/state
  HOST_PERSONAL_EXECUTOR=$(cat "$computer_dir/executor")
  unset HOST_ORCH_KEY HOST_SHARED_KEY_ROOT HOST_PROVIDER_VAULT_PREVIOUS_KEYS
  export HOST_ORCH_URL HOST_PERSONAL_KEY_ROOT HOST_STATE_ROOT HOST_PERSONAL_EXECUTOR
  exec "$prog_dir/hostworker" -action "$@"
 )
}

# Used inside a subshell so the terminal is restored even on a failed action.
hide_input() {
  input_error="could not hide input in this terminal."
  if [ -t 0 ]; then
    tty_saved=$(stty -g 2>/dev/null) || tty_saved=
    [ -n "$tty_saved" ] || die "$input_error" "$input_error"
    restore_input_tty() {
      stty "$tty_saved" 2>/dev/null || true
      printf '\n' >&2
    }
    trap restore_input_tty 0
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    stty -echo 2>/dev/null || die "$input_error" "$input_error"
  fi
}

variables_command() (
  set +x
  connected_error="the computer is not connected."
  [ -x "$prog_dir/hostworker" ] && [ -f "$computer_dir/orch-url" ] || die "$connected_error" "$connected_error"
  if [ "${1:-}" = set ]; then
    hide_input
  fi
  machine_action variables "$@"
)

# The provider credential goes from stdin directly to the release's hostpair.
# The terminal stays hidden only while that process reads it, including on interruption.
provider_key() (
  set +x
  case "${1:-}" in
    gemini|GEMINI_API_KEY) provider=gemini ;;
    deepseek|DEEPSEEK_API_KEY) provider=deepseek ;;
    *) die "используйте: breans provider-key gemini|deepseek [--remove]" "use: breans provider-key gemini|deepseek [--remove]" ;;
  esac
  shift
  if [ "$#" -eq 1 ] && [ "$1" = --remove ]; then
    "$prog_dir/hostpair" -action provider-key -key-root "$computer_dir/machine" -provider "$provider" -remove-provider-key </dev/null
    say "Сохранённый ключ удалён. Чтобы применить изменение, выполните breans restart." \
      "The saved key is removed. Run breans restart to apply the change."
    return
  fi
  [ "$#" -eq 0 ] || die "ключ вводится только через стандартный ввод." \
    "the key must be provided on standard input."
  hide_input
  if [ -t 0 ]; then
    say "Вставьте ключ API и нажмите Enter. Ввод не отображается." \
      "Paste the API key and press Enter. Input is hidden." >&2
  fi
  "$prog_dir/hostpair" -action provider-key -key-root "$computer_dir/machine" -provider "$provider"
  if [ -t 0 ]; then
    restore_input_tty
    trap - 0 HUP INT TERM
  fi
  say "Ключ сохранён на этом компьютере. Чтобы применить изменение, выполните breans restart." \
    "The key is saved on this computer. Run breans restart to apply the change."
)

# logins lists and changes the provider logins of this computer (IMPL-084 D-192) through the program's own local action.
logins_command() {
  [ -x "$prog_dir/hostworker" ] || die "Программа не установлена." "The program is not installed."
  exec "$prog_dir/hostworker" -action logins -home "$home_dir" -state "$computer_dir/state" -- "$@"
}

desktop_command() {
  command=${1:-status}
  [ "$#" -eq 0 ] || shift
  case "$command" in
    install|status|permissions|run) ;;
    *) die "desktop: install|status|permissions|run" "desktop: install|status|permissions|run" ;;
  esac
  [ -x "$prog_dir/hostworker" ] || die "Программа не установлена." "The program is not installed."
  exec "$prog_dir/hostworker" -action "desktop-$command" -home "$home_dir" -- "$@"
}

screen_verify_app() {
  codesign --verify --deep --strict -R="$2" "$1" >/dev/null 2>&1
}

# Verify the image against the digest in the signed Breans CLI before mounting it.
screen_install_tailremote() (
  destination=${tailremote_app%/*}
  url=https://github.com/LewisOrton/tailremote/releases/download/v2.2.0/TailRemote-arm64.dmg
  checksum=181ae427ca632c908def38787fabd0f18744af87a6139a345270bdd4ce88fa24
  mkdir -p "$destination" && stage=$(mktemp -d "$destination/.breans-screen.XXXXXX") || exit 1
  mounted=
  trap 'if [ -n "$mounted" ]; then hdiutil detach "$mounted" >/dev/null 2>&1 || exit 1; fi; rm -rf "$stage"' EXIT
  trap 'exit 1' HUP INT TERM
  archive=$stage/${url##*/}
  curl -q --fail --silent --show-error --location --proto '=https' --proto-redir '=https' \
    --connect-timeout 10 --max-time 120 --output "$archive" "$url" || exit 1
  printf '%s  %s\n' "$checksum" "$archive" | shasum -a 256 -c --status || exit 1
  mkdir "$stage/payload" || exit 1
  hdiutil attach -nobrowse -readonly -mountpoint "$stage/payload" "$archive" >/dev/null 2>&1 || exit 1
  mounted=$stage/payload
  ditto "$mounted/TailRemote.app" "$stage/TailRemote.app" || exit 1
  screen_verify_app "$stage/TailRemote.app" "$tailremote_signature" &&
    spctl --assess --type execute "$stage/TailRemote.app" >/dev/null 2>&1 &&
    mv -n "$stage/TailRemote.app" "$destination/"
)

# macOS provides JavaScript for Automation on every supported version. Read
# JSON on stdin so local API details never go into the process arguments or output.
screen_json() {
  osascript -l JavaScript -e '
    ObjC.import("Foundation")
    function run(args) {
      const input = $.NSFileHandle.fileHandleWithStandardInput.readDataToEndOfFile
      const data = JSON.parse(ObjC.unwrap($.NSString.alloc.initWithDataEncoding(input, $.NSUTF8StringEncoding)))
      if (!data || typeof data !== "object" || Array.isArray(data)) throw Error("Invalid status")
      const tsHost = /^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+ts\.net$/
      if (args[0] === "tailnet") {
        if (data.BackendState !== "Running" || !data.Self || data.Self.Online !== true) return "offline"
        if (data.TUN === false) return "tun"
        const host = String(data.Self.DNSName || "").replace(/\.$/, "").toLowerCase()
        if (!tsHost.test(host) ||
            !Array.isArray(data.CertDomains) || !data.CertDomains.includes(host)) return "dns"
        return host
      }
      if (args[0] === "host") {
        if (data.platform !== "macos") return "unavailable"
        if (!data.direct || data.direct.enabled !== false || data.direct.listening === true) return "direct"
        const match = /^https:\/\/([^/:?#]+):7443$/.exec(data.url || "")
        if (!match || !tsHost.test(match[1]) || (args[1] && data.url !== args[1]) || data.networkError) return "unavailable"
        if (data.screenRecording !== true || data.accessibility !== true) return "permissions"
        if (!Array.isArray(data.displays) || data.displays.length === 0) return "display"
        return data.url
      }
      const authority = args[1] + ":7443"
      const local = /^http:\/\/(?:127\.0\.0\.1|localhost):17581\/?$/
      const configs = [data].concat(Object.values(data.Foreground || {}))
      for (const config of configs) {
        for (const key of Object.keys(config.AllowFunnel || {})) {
          if (config.AllowFunnel[key] !== true) continue
          const entry = (config.Web || {})[key] || (data.Web || {})[key]
          if (key.endsWith(":7443") || Object.values((entry || {}).Handlers || {}).some(handler => local.test(handler.Proxy))) {
            return "conflict"
          }
        }
      }
      let state = "empty"
      for (const config of configs) {
        const tcp = (config.TCP || {})["7443"]
        const entries = Object.keys(config.Web || {}).filter(key => key.endsWith(":7443"))
        if (!tcp && entries.length === 0) continue
        if (config !== data || !tcp || tcp.HTTPS !== true || entries.length !== 1 || entries[0] !== authority) return "conflict"
        const handlers = config.Web[authority].Handlers || {}
        if (Object.keys(handlers).length !== 1 || !handlers["/"] || !local.test(handlers["/"].Proxy)) return "conflict"
        state = "ready"
      }
      return state
    }' "$@" 2>/dev/null
}

screen_serve_status() {
  config=$(TERM=dumb "$tailscale" serve status --json 2>/dev/null) || return 1
  printf '%s' "$config" | screen_json serve "$screen_host"
}

screen_host_status() {
  curl -q --silent --fail --noproxy '*' --max-time 3 http://127.0.0.1:17581/api/status |
    screen_json host "${1:-}"
}

screen_command() (
  usage="breans screen install|prepare|start|status|stop"
  [ "$#" -eq 1 ] || die "Использование: $usage" "Usage: $usage"
  case "$1" in install|prepare|start|status|stop) ;; *) die "Использование: $usage" "Usage: $usage" ;; esac
  action=$1
  [ "$(uname -s)" = Darwin ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null)" = 1 ] &&
    [ "$(sw_vers -productVersion | cut -d. -f1)" -ge 13 ] ||
    die "Экран поддерживается на Mac с Apple Silicon и macOS 13 или новее." "Screen requires Apple Silicon and macOS 13 or later."
  [ "$(id -u)" != 0 ] || die "Запустите команду от пользователя Mac." "Run this command as the Mac user."
  unset TAILREMOTE_SETTINGS_PATH
  screen_system_apps=/Applications
  tailremote_app=$screen_system_apps/TailRemote.app
  if [ ! -e "$tailremote_app" ] && [ ! -L "$tailremote_app" ]; then
    user_app=$HOME/Applications/TailRemote.app
    if [ -e "$user_app" ] || [ -L "$user_app" ] || [ ! -w "$screen_system_apps" ]; then
      tailremote_app=$user_app
    fi
  fi
  tailremote=$tailremote_app/Contents/MacOS/TailRemote
  tailremote_signature='anchor apple generic and identifier "com.reddawn.tailremote" and certificate leaf[subject.OU] = "SM85ZMALZ9"'
  tailscale_signature='anchor apple generic and (identifier "io.tailscale.ipn.macsys" or identifier "io.tailscale.ipn.macos") and certificate leaf[subject.OU] = "W5364U7YZB"'
  if [ ! -e "$tailremote_app" ] && [ ! -L "$tailremote_app" ]; then
    case "$action" in
      stop) say "TailRemote остановлен." "TailRemote is stopped."; return 0 ;;
      status) die "TailRemote ещё не установлен. Выполните breans screen start." "TailRemote is not installed. Run breans screen start." ;;
    esac
    screen_install_tailremote ||
      die "Не удалось скачать, проверить или установить TailRemote 2.2.0." "Could not download, verify, or install TailRemote 2.2.0."
  fi
  [ -x "$tailremote" ] && screen_verify_app "$tailremote_app" "$tailremote_signature" ||
    die "Не удалось проверить подпись TailRemote." "TailRemote signature verification failed."
  case "$action" in
    install) printf '%s\n' installed; return 0 ;;
    prepare)
      state=$(screen_host_status) || state=unavailable
      case "$state" in
        https://*) printf '%s\n' "$state" ;;
        *) printf '%s\n' installed ;;
      esac
      return 0
      ;;
  esac
  if [ "$action" = stop ]; then
    "$tailremote" stop >/dev/null 2>&1 ||
      die "Не удалось остановить TailRemote." "Could not stop TailRemote."
    for delay in 1 1 1 1 1; do
      probe=0
      curl -q --silent --noproxy '*' --max-time 1 --output /dev/null http://127.0.0.1:17581/ || probe=$?
      if [ "$probe" -eq 7 ]; then
        say "TailRemote остановлен." "TailRemote is stopped."
        return 0
      fi
      sleep "$delay"
    done
    die "Локальный порт TailRemote ещё отвечает." "The local TailRemote port is still responding."
  fi

  tailscale=
  # Match TailRemote's lookup order so we verify the same tailnet and Serve configuration.
  for app in "$screen_system_apps/Tailscale.app" "$screen_system_apps/Tailscale.localized/Tailscale.app"; do
    if [ -e "$app" ] || [ -L "$app" ]; then
      [ -x "$app/Contents/MacOS/Tailscale" ] && screen_verify_app "$app" "$tailscale_signature" ||
        die "Не удалось проверить подпись Tailscale." "Tailscale signature verification failed."
      tailscale=$app/Contents/MacOS/Tailscale
      break
    fi
  done
  if [ -z "$tailscale" ]; then
    for cli in /opt/homebrew/bin/tailscale /usr/local/bin/tailscale; do
      if [ -x "$cli" ]; then tailscale=$cli; break; fi
    done
  fi
  if [ -z "$tailscale" ]; then
    die "Активное подключение Tailscale не найдено. Для своего VPN настройте Direct Network в приложении TailRemote на Mac." \
      "No active Tailscale connection. For an existing VPN, configure Direct Network in the TailRemote app on the Mac."
  fi
  tailnet=$(TERM=dumb "$tailscale" status --json --peers=false 2>/dev/null) || tailnet=
  screen_host=$(printf '%s' "$tailnet" | screen_json tailnet) || screen_host=offline
  case "$screen_host" in
    offline)
      die "Активное подключение Tailscale не найдено. Для своего VPN настройте Direct Network в приложении TailRemote на Mac." \
        "No active Tailscale connection. For an existing VPN, configure Direct Network in the TailRemote app on the Mac." ;;
    tun)
      die "Подключите Tailscale с поддержкой TUN." "Connect Tailscale with TUN enabled." ;;
    dns)
      die "Включите MagicDNS и HTTPS Certificates в https://login.tailscale.com/admin/dns." \
        "Enable MagicDNS and HTTPS Certificates at https://login.tailscale.com/admin/dns." ;;
  esac
  serve=$(screen_serve_status) || serve=unknown
  case "$serve" in
    empty|ready) ;;
    *) die "Проверьте конфигурацию Tailscale Serve и частный порт 7443." "Check Tailscale Serve and private port 7443." ;;
  esac
  if [ "$action" = start ]; then
    "$tailremote" direct off >/dev/null 2>&1 ||
      die "Не удалось отключить Direct Network в TailRemote." "Could not disable TailRemote Direct Network."
    "$tailremote" start --headless >/dev/null 2>&1 ||
      die "TailRemote не запустился. Убедитесь, что на Mac открыт сеанс пользователя." "TailRemote could not start. Check that the Mac user has a desktop session."
    serve=$(screen_serve_status) || serve=unknown
    case "$serve" in
      ready|empty) ;;
      *)
        "$tailremote" stop >/dev/null 2>&1 || :
        die "Прекращён запуск TailRemote. Не удалось подтвердить частный порт 7443." "TailRemote start was interrupted because private port 7443 could not be verified."
        ;;
    esac
  fi
  url=https://$screen_host:7443
  state=$(screen_host_status "$url") || state=unavailable
  case "$state" in
    permissions)
      die "Разрешите TailRemote запись экрана и универсальный доступ в настройках macOS. При запросе перезапустите TailRemote и выполните breans screen start." \
        "Allow TailRemote screen recording and Accessibility in macOS System Settings. Restart TailRemote if prompted and run breans screen start." ;;
    display)
      die "Подключите дисплей или добавьте виртуальный дисплей в TailRemote." "Connect a display or add a virtual display in TailRemote." ;;
    "$url")
      if [ "$serve" = ready ]; then printf '%s\n' "$url"; return 0; fi ;;
  esac
  die "Экран недоступен. Проверьте подключение Tailscale и выполните breans screen start." \
    "Screen is unavailable. Check the Tailscale connection and run breans screen start."
)

case "${1:-}" in
  screen) shift; screen_command "$@" ;;
  desktop) shift; desktop_command "$@" ;;
  logins) shift; logins_command "$@" ;;
  provider-key) shift; provider_key "$@" ;;
  passcode) passcode_reset "${2:-}" ;;
  secure) with_change secure ;;
  generate) generate ;;
  enroll) shift; with_change enroll "$@" ;;
  connect) with_change connect ;;
  status) local_status ;;
  diagnostics) shift; diagnostics "$@" ;;
  stop)
    stop_local keep
    say "Локальный исполнитель остановлен. Чтобы отключить запуск при входе, выполните breans autostart off." \
      "The local worker is stopped. To turn off launch at sign-in, run breans autostart off."
    ;;
  start) start ;;
  update) shift; update "$@" ;;
  autostart) with_change autostart "${2:-}" ;;
  restart) restart ;;
  reset) shift; reset "$@" ;;
  uninstall) shift; uninstall "$@" ;;
  work) work "${2:-}" ;;
  workcore) shift; workcore_command "$@" ;;
  folders) shift; folders "$@" ;;
  devices) shift; devices "$@" ;;
  variables) shift; with_change variables_command "$@" ;;
  help|--help|-h|'') help_commands ;;
  *) help_commands; exit 2 ;;
esac
