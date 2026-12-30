<div align="center">

# Local AI Studio

**Your AI. Your computer. Your rules.**

Локальные нейросети, голосовое общение и агент для работы с файлами и приложениями.

[![Latest release](https://img.shields.io/github/v/release/gusev1alex/LocalAIStudio?style=flat-square&color=8b5cf6)](https://github.com/gusev1alex/LocalAIStudio/releases/latest)
![Platform](https://img.shields.io/badge/platform-macOS%20%7C%20Windows-555555?style=flat-square)
![Local AI](https://img.shields.io/badge/AI-local-8b5cf6?style=flat-square)

[![Download macOS](https://img.shields.io/badge/Download-macOS%20(Apple%20Silicon)-805ad5?style=for-the-badge&logo=apple&logoColor=white)](https://github.com/gusev1alex/LocalAIStudio/releases/latest/download/LocalAIStudio-darwin-arm64.zip)
[![Download Windows](https://img.shields.io/badge/Download-Windows%20x64-805ad5?style=for-the-badge)](https://github.com/gusev1alex/LocalAIStudio/releases/latest/download/LocalAIStudio-windows-amd64.zip)

[Все версии и файлы](https://github.com/gusev1alex/LocalAIStudio/releases) · [Установка](#установка) · [Возможности](#возможности) · [Агент](#агент)

![Local AI Studio — чат](docs/screens/chat.png)

</div>

## Скачать

Готовые приложения находятся в **Releases → Assets**, исходники компилировать не нужно.

| Платформа | Скачать последнюю версию |
| :--- | :--- |
| macOS, Apple Silicon (M-серия) | [**ZIP для Mac**](https://github.com/gusev1alex/LocalAIStudio/releases/latest/download/LocalAIStudio-darwin-arm64.zip) |
| Windows 64-bit | [**ZIP для Windows**](https://github.com/gusev1alex/LocalAIStudio/releases/latest/download/LocalAIStudio-windows-amd64.zip) |

[Страница последнего релиза, контрольные суммы и подписи](https://github.com/gusev1alex/LocalAIStudio/releases/latest).

> Версия для разработчиков. Mac-сборка подписана локально (ad hoc), не нотарифицирована Apple. Windows-сборка скомпилирована, но не проверена на физическом Windows-компьютере. Веса моделей и Python-окружения устанавливаются отдельно.

## Возможности

| Локальные чаты | Голос |
| :--- | :--- |
| Выбор и загрузка GGUF-моделей, история диалогов в SQLite, поиск по архиву, настройка контекста и бюджета памяти. | Разговор с моделью, голосовые пресеты WAV, системные промпты, общий контекст с текстовым чатом. |
| ![Каталог моделей](docs/screens/models.png) | ![Голосовой диалог](docs/screens/voice.png) |

| Агент | Computer Use |
| :--- | :--- |
| Работа с выбранной папкой, создание и редактирование файлов, ограниченные проверки кода, планирование, журнал действий и подтверждения. | Работа с выбранным окном через Accessibility (macOS) или UI Automation (Windows). Управление поддерживаемыми элементами интерфейса. |

![Агент выполняет задачу](docs/screens/agent.png)

Сервер Go работает на loopback, текстовая модель запускается через llama.cpp. После установки весов локальный чат не требует интернета. Предусмотрены подключения для генерации изображений, видео и звука; отдельные модели и совместимые среды требуются дополнительно.

## Установка

1. Распакуйте скачанный ZIP **целиком**. На Mac откройте `Local AI Studio.app`; на Windows — `LocalAIStudio.exe` рядом с папкой Resources. Windows использует оболочку Win32 с Microsoft Edge в режиме приложения либо системный браузер.
2. Установите Python 3.10+ и совместимую сборку [llama.cpp](https://github.com/ggml-org/llama.cpp) с llama-server. Проверьте обнаружение через **Устройство → Мастер среды**.
3. Откройте **Модели**, выберите GGUF, проверьте требования к диску и памяти, источник и лицензию, затем скачайте модель.
4. Выберите Auto, CPU или обнаруженное устройство для следующей загрузки. Ускоритель определяется по выводу llama-server --list-devices. При нехватке памяти или ошибке запуска используется CPU. Название GPU не гарантирует совместимость. MLX предназначен для Apple Silicon.

<details>
<summary>Ручная настройка среды</summary>

Используйте комплектный runtime.py или переменные LOCALAI_PYTHON и LOCALAI_LLAMA_SERVER. Указывайте исполняемые файлы только из доверенной установки.

```sh
python3 scripts/runtime.py --python /opt/homebrew/bin/python3 --llama /opt/homebrew/bin/llama-server
python3 scripts/runtime.py --device auto --launch "$HOME/Applications/Local AI Studio.app"
```

```powershell
py -3 scripts/runtime.py --llama "C:\Tools\llama.cpp\llama-server.exe" --device auto --launch ".\LocalAIStudio\LocalAIStudio.exe"
```

</details>

## Агент

Откройте **Агент** и выберите отдельную папку, содержащую только файлы, доступные модели. По умолчанию используется песочница Studio. Согласуйте чтение корня. Опция создания новых файлов действует до конца задачи. Изменения существующего файла, запуск процесса, сетевой запрос, установка и действия с окном требуют отдельных решений. Просмотрите путь, аргументы, фактическое изменение и источник перед подтверждением. Для удаления файл перемещается в скрытый файл .las-trash-* в корне проекта.

Пример задачи — «Прочитай note.txt и сохрани первое слово в answer.txt». Модель сама выбирает шаги. Для сложной задачи можно попросить сначала составить план. Проверьте журнал, результат и созданные файлы. Маленькая модель может ошибиться. Пауза срабатывает на границе шагов, остановка отменяет текущий запрос. Уже выполненные действия сохраняются. Продолжение доступно в том же сеансе. После перезапуска доступен журнал, для новых действий создайте новую задачу.

- Доступны просмотр папки, поиск, чтение текстовых файлов, создание, сравнение и точечная замена единственного совпадения. Запуск команд ограничен версиями программ, python3 -m py_compile и javac без процессоров аннотаций на отдельных копиях. Универсального shell нет.
- Команды и содержимое наблюдений могут попасть в локальный журнал. Фильтры распространённых секретов не распознают все форматы. Исключайте конфиденциальные данные заранее. Не давайте доступ к рабочему каталогу, который одновременно меняет недоверенный процесс.
- В **Computer Use** отдельно запросите список окон и выберите одно окно. Модель получает роли, названия и координаты элементов через Accessibility на Mac или UI Automation на Windows. Визуальный анализ пикселей не используется. Перемещение окна или смена заголовка может потребовать повторного выбора. Действия ограничены поддерживаемыми кнопками, заменой значения текстового поля и прокруткой. Предоставляйте системные разрешения только осознанно. Действия в чужих приложениях могут иметь внешние последствия.
- Для пробных задач выбирайте отдельную тестовую папку и используйте dry-run. Не давайте агенту доступ к файлам, которые не относятся к задаче.

## Производительность

Пример измерения на MacBook Air M5, Qwen 2B: **69,1 токена/с**, первый токен через **0,53 с**, RSS **1523 МиБ**. Это результат одного локального теста, а не гарантия скорости на других устройствах, моделях или контекстах.

## Голос и медиа

Голосовой режим использует историю чата. Разрешение микрофона нужно только для живого ввода. Импортируйте WAV, который имеете право использовать. Для медиа предусмотрены LOCALAI_MEDIA_PYTHON, LOCALAI_IMAGE_PYTHON и LOCALAI_VOICE_ROOT. Голосовые зависимости описаны в `python/voice.py`, графические — в `python/media-requirements.txt`. Голос и ускорители на Windows пока не проверены на реальном оборудовании.

## Обновления

Проверка GitHub Releases выключена по умолчанию. После включения пользователь отдельно запрашивает проверку и подготовку. Проверяются закреплённый репозиторий gusev1alex/LocalAIStudio, тег, версия, подпись Ed25519, размер, SHA-256 и состав ZIP. Подготовленный пакет находится в updater/installed-app внутри локальных данных. Откат относится к подготовленной копии. Замена работающего клиента выполняется вручную.

Открытый ключ Ed25519 для проверки манифеста

```text
67b99069b72d23cacacab1dfc79ee5406a6546e92c66c89ca4d68f9627a21ff4
```

Закрытый ключ хранится у владельца вне репозитория и CI. Скрипт подписи ожидает отдельный каталог с режимом 0700 и файл с режимом 0600. Не публикуйте ключ и не передавайте его в командной строке. Храните зашифрованную резервную копию отдельно.

## Сборка из исходников

Go 1.26+, macOS 14+ с инструментами разработчика Apple или Windows x64 с MinGW, Zig либо MSVC. Без Zig скрипт macOS создаёт только .app.

```sh
(cd backend && go test -race ./...)
bash scripts/build.sh
python3 scripts/check_agent.py "artifacts/v050/Local AI Studio.app/Contents/Resources"
```

На Windows запустите `scripts/build_windows.ps1` в PowerShell. Тест check_agent.py требует локальный Qwen 2B. Две файловые задачи проверяются автоматически. Для отдельной проверки исправлений и компиляции запустите scripts/check_edits.py с тем же каталогом Resources.

Сведения о сторонних компонентах и их лицензиях: [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

---

<div align="center">

[Скачать](https://github.com/gusev1alex/LocalAIStudio/releases/latest) · [Сообщить об ошибке](https://github.com/gusev1alex/LocalAIStudio/issues)

</div>
