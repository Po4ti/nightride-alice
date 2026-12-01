# nightride-alice

Мод добавляет голосовой запуск семи станций Nightride FM на Яндекс Станции Лайт 2 (Plum). Во время радио кольцо работает как эквалайзер в цветах выбранной станции, а дисплей показывает время с начала текущего трека. После остановки радио возвращается прежняя настройка штатных часов. [Nightride FM](https://nightride.fm/)

## Требования

- Яндекс Станция Лайт 2 с уже настроенным доступом `root` по SSH. Другие модели Станции не проверялись.
- Интернет на колонке для потока Nightride FM, метаданных трека и работы Алисы.
- Go 1.23 или новее для сборки. Go-зависимости входят в стандартную библиотеку. [Загрузки Go](https://go.dev/dl/)
- PowerShell 7 и клиент OpenSSH на компьютере для установки и удаления. Вход по SSH должен работать без интерактивного запроса.

## Сборка и установка

Соберите Linux ARM64 из корня проекта.

```powershell
.\build-nightride.ps1
```

Для сборки в Linux или WSL можно вызвать Go напрямую.

```sh
mkdir -p .build
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags=-s -o .build/nightride-voice-linux-arm64 .
```

В PowerShell подставьте IP-адрес или имя своей колонки. По умолчанию используется SSH-порт `2222`.

```powershell
$target = @{ StationHost = '192.168.1.50'; SshPort = 2222 }
ssh -o BatchMode=yes -p $target.SshPort "root@$($target.StationHost)" 'id -u'
.\install-nightride.ps1 @target
.\install-nightride.ps1 @target -Apply
```

Проверка SSH должна вывести `0`. Первый запуск установщика показывает, что будет сделано. Ключ `-Apply` копирует сборку и скрипты в `/data/nightride-voice`, запускает службу сразу и добавляет `/etc/init.d/S99znightride` для запуска при загрузке. Если системный раздел был смонтирован для чтения, установщик временно открывает запись и затем возвращает прежний режим.

При необходимости можно указать путь к готовому Linux ARM64-бинарнику ключом `-Binary`. Чтобы добавить автозапуск к уже установленному моду, используйте `.\install-nightride.ps1 @target -Apply -AutostartOnly`.

## Голосовые команды

| Станция | Пример команды |
| --- | --- |
| Nightride FM | «Алиса, включи найтрайд» |
| ChillSynth | «Алиса, включи чилл синт» |
| Datawave | «Алиса, включи дата вейв» |
| SpaceSynth | «Алиса, включи спейс синт» |
| Darksynth | «Алиса, включи дарксинт» |
| Horrorsynth | «Алиса, включи хоррор синт» |
| EBSM | «Алиса, включи бади синт |

Чтобы переключить станцию, назовите новую. Для остановки скажите "Алиса, выключи радио".

Чтобы узнать текущий трек, спросите "Алиса, что сейчас играет?".

## Обновление и удаление

Для обновления соберите новую версию, сохраните текущую и установите новую.

```powershell
.\build-nightride.ps1
.\uninstall-nightride.ps1 @target -Apply -KeepBackup
.\install-nightride.ps1 @target -Apply
```

Предыдущая версия хранится в `/data/nightride-voice.disabled`. После проверки новой версии удалите только резервную копию.

```powershell
.\uninstall-nightride.ps1 @target -Apply -PreviousVersionOnly
```

Если новая версия не подошла, верните сохранённую. Если новая версия была установлена, она сохранится в `/data/nightride-voice.backup-before-rollback`.

```powershell
ssh -p $target.SshPort "root@$($target.StationHost)" 'set -e
current=/data/nightride-voice
saved=$current.disabled
rollback=$current.backup-before-rollback
test -x "$saved/nightride-voice"
test ! -e "$rollback" && test ! -L "$rollback" || exit 1
if [ -d "$current" ]; then
    sh "$current/nightride-service.sh" stop
    mv "$current" "$rollback"
fi
mv "$saved" "$current"
sh "$current/nightride-service.sh" start'
.\install-nightride.ps1 @target -Apply -AutostartOnly
```

Полное удаление останавливает службу и удаляет файлы мода, его резервные копии и запись автозапуска. Первый вызов показывает список действий.

```powershell
.\uninstall-nightride.ps1 @target
.\uninstall-nightride.ps1 @target -Apply
```

## Диагностика

```powershell
ssh -p $target.SshPort "root@$($target.StationHost)" 'sh /data/nightride-voice/nightride-service.sh status'
ssh -p $target.SshPort "root@$($target.StationHost)" 'tail -n 50 /data/nightride-voice/service.log'
```

- Если слышен ответ Алисы вместо радио, попробуйте команду из таблицы и проверьте журнал службы.
- Если плеер пишет `The speaker is busy`, остановите штатное воспроизведение и повторите команду. Плееру нужен свободный аудиовыход.
- Для проверки одного аудиопотока без голосовой команды выполните по SSH `sh /data/nightride-voice/nightride-radio.sh darksynth`. Остановка по `Ctrl+C`.
- Если радио играет без счётчика, проверьте сообщения `track time metadata` и `track clock` в журнале. Счётчик зависит от метаданных Nightride FM.

## Как устроен мод

- [nightride-voice.go](nightride-voice.go) подключается к локальному интерфейсу Алисы, распознаёт команды из заданного списка и управляет плеером.
- [nightride-radio.sh](nightride-radio.sh) запускает GStreamer из прошивки и выводит звук через ALSA. Параметр `ssl-strict=false` отключает проверку сертификата для аудиопотока в GStreamer.
- [nightride-equalizer.go](nightride-equalizer.go) анализирует PCM и управляет тремя RGB-зонами кольца.
- [nightride-metadata.go](nightride-metadata.go) читает метаданные станций. Этими данными пользуются счётчик и голосовая озвучка трека.
- [nightride-native-clock.go](nightride-native-clock.go) запоминает, были ли включены штатные часы, и возвращает эту настройку после радио. Файл восстановления позволяет вернуть её и после сбоя службы.
- [nightride-service.sh](nightride-service.sh) и [nightride-autostart.sh](nightride-autostart.sh) управляют запуском, остановкой и регистрацией в `init.d`.

Для локальной проверки выполните `go test ./...` и `go vet ./...`. Тесты покрывают разбор команд, переключение плеера, обработку PCM, таймер и восстановление настройки часов. Полный набор тестов запускается в Linux или WSL.

Описание формата событий Алисы использовано из [ytm-alice](https://github.com/SPAWNRYS-ban/ytm-alice/blob/main/source/ipc.go). Справка по управлению кольцом и аппаратной платформе приведена в документации Yandex Station Extended. [Подсветка](https://hackalice.me/recipes/led/) · [Станция Лайт 2](https://hackalice.me/devices/station-lite2/)
