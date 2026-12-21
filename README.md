# Breans — Мой компьютер

Клиент подключает ваш Mac или компьютер с Linux к Breans. С его помощью ассистент выполняет поручения в выбранной папке, а локальное ядро «Работы» хранит состояние и результаты на компьютере.

[Скачать последнюю сборку](https://github.com/shanja-glinka/breans-my-computer/releases/latest) · [Исходники](source/README.md) · [Проверки CI](https://github.com/shanja-glinka/breans-my-computer/actions/workflows/client.yml) · [Сообщить о проблеме](https://github.com/shanja-glinka/breans-my-computer/issues)

## До подключения

Программа работает с правами вашего пользователя. Для первого знакомства выберите отдельную папку с копией проекта. Команды могут изменять файлы. Подключение подтверждаете вы в Breans. После подключения клиент работает в фоне, пытается настроить запуск при входе и получает подписанные обновления с выбранного сайта.

- Breans получает сведения о подключении, разрешениях, поручениях и результатах. Выбранный провайдер модели получает материалы, необходимые для ответа.
- Ключ компьютера, сеанс Telegram и локальная база «Работы» хранятся на компьютере. Локальный сокет доверяет программам того же пользователя ОС.
- Просмотр экрана и управление вводом требуют отдельных разрешений. Кадры проходят через Breans в памяти. Подробности о правах и данных есть в [описании клиента](source/README.md).

## Скачать и проверить

В [последнем выпуске](https://github.com/shanja-glinka/breans-my-computer/releases/latest) выберите один архив. Архитектуру процессора можно узнать командой `uname -m`. На Mac с Apple Silicon выбирайте arm64 даже в терминале Rosetta. Команда `sysctl -n hw.optional.arm64` на таком Mac вернёт `1`.

| Компьютер | Окончание имени архива |
| --- | --- |
| Mac с Apple Silicon | `darwin-arm64.tar.gz` |
| Mac с Intel | `darwin-amd64.tar.gz` |
| Linux на x86-64 | `linux-amd64.tar.gz` |
| Linux на ARM64 | `linux-arm64.tar.gz` |

На странице выпуска есть номер серии, метка сборки и команда проверки для этой версии. Скачайте также исходники **того же тега** и откройте терминал в распакованном каталоге исходников. Для проверки нужны Python 3.9+ и Go 1.27.2. При первом запуске Go загрузит зависимости через публичный прокси. С готовым кешем работает `--offline`.

```sh
python3 -B verify.py АРХИВ --release МЕТКА --serial СЕРИЯ --extract verified
```

Команда собирает программу проверки из исходников, сверяет подпись манифеста, метку, серию и каждый файл для вашей системы. Только после успеха она создаёт новый каталог `verified`. Если команда завершилась ошибкой, остановитесь. Для проверки другого компьютера укажите, например, `--target linux-arm64`.

**Откуда берётся доверие.** Сверьте номер серии и метку с интерфейсом Breans или подписанным [манифестом стенда](https://threads.staging.biba-boba.com/personal/release.json). По умолчанию программа использует [публичные ключи](trust/release-keys.json) из этого репозитория. Для независимой проверки передайте через `--trust` уже доверенный список, полученный отдельно. Получение архива и проверяющей программы из единственного источника оставляет доверие к этому источнику. `SHA256SUMS` помогает обнаружить повреждение при загрузке. Подпись Breans покрывает содержимое пакета. Она не свидетельствует о подписи Apple или нотариальной проверке macOS.

После проверки установите клиент для бета-стенда без `sudo`.

```sh
sh verified/install.sh --local-feed "$PWD/verified" https://threads.staging.biba-boba.com
```

В Breans откройте «Мой компьютер», выберите ручное подключение и следуйте подсказкам терминала. Адрес сайта останется источником обновлений. Перед подтверждением сверьте компьютер и разрешения. Коды подключения никому не пересылайте.

## Управлять доступом

В таблице `breans` обозначает путь к команде, который установщик напечатает в терминале. При стандартной установке это `$HOME/.local/share/breans-my-computer/bin/breans`.

| Действие | Команда |
| --- | --- |
| Посмотреть версию, подключение и состояние | `breans status` |
| Предпросмотр отчёта для поддержки | `breans diagnostics` |
| Остановить до следующего запуска | `breans stop` |
| Остановить и убрать запуск при входе | `breans autostart off` |
| Проверить обновления | `breans update` |
| Удалить программу с подтверждением | `breans uninstall` |

Для полного отключения отзовите регистрацию компьютера в Breans и отдельно отзовите ненужные разрешения у внешних сервисов. Обычное удаление сохраняет проекты и локальные данные «Работы».

## Проверка исходников

В `source` находится отобранный снимок кода трёх программ. `hostpair` отвечает за подключение, `hostworker` выполняет поручения, `workcore` хранит состояние и журнал. Сборка для чтения и испытаний не подключает компьютер и не включает дистрибутивную конфигурацию Breans.

```sh
python3 -B source/build.py ../breans-bin --target linux/amd64
python3 -B -m unittest discover -s ci -p 'test_*.py'
```

Уберите `--target`, чтобы собрать все четыре варианта. В CI на каждой архитектуре запускается локальный проект с выключенным исполнителем. Проверяем, что повторы одной команды создают одно поручение, текст сохраняется, а остановка действует после перезапуска.

Официальные файлы собираются в отдельном контуре Breans с настройками выпуска и подписью. Перед публикацией CI проверяет официальный подписанный манифест, сценарии установки и руководство, запускает проверенную версию WorkCore на каждой системе и повторно сверяет содержимое четырёх архивов. Локальная сборка получает другую метку, поэтому побайтовое совпадение бинарных файлов не заявляется. `provenance.json` связывает коммит исходников, публичный тег, развёрнутую версию и хеши пакетов. Он описывает выпуск. Подписанный документ — `release.json`.

- [Состав исходников и входы сборки](source/SOURCE.json) · [Сценарии выпуска](source/RELEASE-SOURCE.json) · [Контрольные суммы](source/SHA256SUMS)
- [Компоненты Go и ресурсы](source/SBOM.cdx.json) · [Уведомления авторов](source/UPSTREAM-NOTICES.json) · [Исходники и уведомления Rust/WASM](wasm/README.md)

Код опубликован для проверки. Публикация не добавляет отдельной открытой лицензии на собственный код Breans. Для сторонних компонентов действуют условия их авторов.

## Обратная связь

В бете ориентируйтесь на последний опубликованный выпуск. В [Issues](https://github.com/shanja-glinka/breans-my-computer/issues) укажите систему, архитектуру, версию и шаги воспроизведения. Удалите личные данные, коды и ключи. Для конфиденциальных сообщений используйте [закрытый канал](https://github.com/shanja-glinka/breans-my-computer/security/advisories/new).

## English

[Download the latest beta](https://github.com/shanja-glinka/breans-my-computer/releases/latest) for macOS or Linux on arm64 or amd64. Download the matching source tag and run the verification command from the release notes before installing. The verifier checks the signed manifest and every platform file against the expected release and serial. Supply a separately trusted public key list with `--trust` when available. Run only the verified installer as your own user. It can start at login and receive updates from the Breans site you choose.

See [source build instructions, data and permissions](source/README.md). Use `breans autostart off` to stop the service and disable startup. Revoke the computer in Breans and withdraw external provider access separately. Standard uninstall keeps your projects and Work data. [Report security issues privately](https://github.com/shanja-glinka/breans-my-computer/security/advisories/new).
