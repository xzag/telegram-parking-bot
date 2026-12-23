# Перенос Parking Bot между VPS

Этот сценарий рассчитан на Linux с systemd. Исходная установка использует `/opt/parking-bot/.env` и `/opt/parking-bot/parking.db`, новая хранит конфигурацию в `/etc/parking-bot/parking.env` и базу в `/var/lib/parking-bot/parking.db`. Имя службы на обоих серверах — `parking-bot.service`.

**Основное правило — один работающий экземпляр с данным токеном.** Сначала проведите репетицию без подключения к Telegram. Остановите старый экземпляр только для финального снимка и переключения. Назначьте окно с низкой активностью вдали от 06:00 и смены дня по Новосибирску.

Если какая-либо проверка завершилась ошибкой, остановитесь на этом шаге. Не используйте `init` при переезде. Не копируйте один файл работающей SQLite-базы через `cp` или `scp` — часть записей может находиться в [журнале WAL](https://www.sqlite.org/wal.html). Команда `backup` получает [согласованный снимок](https://www.sqlite.org/lang_vacuum.html#vacuum_with_an_into_clause).

## 1. Подготовка

* На обеих VPS [скачайте один и тот же релиз](README.MD#скачать-релиз-на-linux) с поддержкой `-backup` и `-check` для архитектуры соответствующего сервера. Выполняйте `./scripts/deploy.sh` из распакованного архива. Старая программа может игнорировать новые флаги, поэтому скрипт использует бинарник из архива.
* Проверьте SSH-ключи обоих хостов. В командах на рабочей машине `old-vps` и `new-vps` обозначают ваши SSH-алиасы с обычным пользователем и sudo. Секреты в команды не вставляйте.
* На старой VPS локально проверьте пути в unit и `.env`. В файле должны быть `BOT_TOKEN`, `PARKING_SPOTS` и корректный `DB_PATH`. Убедитесь, что путь ведёт к используемой базе. Если старая версия задавала места в коде, восстановите список активных мест из таблицы `spots`. Не публикуйте конфигурацию и журналы.
* Проверьте место на диске для базы, снимков и промежуточных файлов. Сверьте системное время. Если токен попал в старые журналы и к ним имели доступ посторонние, перевыпустите токен через BotFather и используйте актуальное значение на сервере, который запускаете.

На **старой VPS** можно проверить сохранившиеся журналы без вывода самого токена. Команда печатает только число строк с похожим URL. Нулевой результат относится к доступным записям журнала.

```bash
sudo journalctl -u parking-bot.service --no-pager -o cat |
  awk '/\/bot[0-9]+:[A-Za-z0-9_-]+\// {n++} END {print n+0}'
```

На **обеих VPS** создайте отдельный закрытый каталог для передачи. Если он уже существует, проверьте его содержимое и используйте новый каталог.

```bash
umask 077
mkdir -m 700 "$HOME/parking-transfer"
```

На **новой VPS** установите сервис без запуска.

```bash
sudo ./scripts/deploy.sh install
sudo systemctl show parking-bot.service -p ActiveState -p UnitFileState
```

Ожидаются состояния `inactive` и `disabled`. Пустую базу не создавайте.

## 2. Репетиция при работающем старом боте

На **старой VPS** подготовьте конфигурацию и пробную копию. Сохраните исходный снимок до завершения переезда. Его путь останется в переменной `$snap` текущего сеанса. Скрипт проверяет копию и выводит количество пользователей, активных мест и бронирований.

```bash
sudo ./scripts/deploy.sh check &&
  sudo install -m 600 -o "$(id -un)" -g "$(id -gn)" \
    /opt/parking-bot/.env "$HOME/parking-transfer/parking.env" &&
  snap=$(sudo ./scripts/deploy.sh backup) &&
  sudo install -m 600 -o "$(id -un)" -g "$(id -gn)" \
    "$snap" "$HOME/parking-transfer/trial.db" &&
  (cd "$HOME/parking-transfer" && sha256sum trial.db > trial.db.sha256)
```

На **рабочей машине** передайте файлы по SSH. Параметр `-3` направляет передачу через вашу машину без копирования приватных SSH-ключей между VPS.

```bash
scp -3 old-vps:parking-transfer/parking.env old-vps:parking-transfer/trial.db \
  old-vps:parking-transfer/trial.db.sha256 new-vps:parking-transfer/
```

На **новой VPS** проверьте сумму и перенесите конфигурацию. Откройте её в редакторе и задайте `DB_PATH=/var/lib/parking-bot/parking.db`. Сохраните тот же токен и список мест. Файл читает systemd. Не выполняйте его через `source`.

```bash
(cd "$HOME/parking-transfer" && sha256sum --check --strict trial.db.sha256) &&
  sudo install -o root -g root -m 600 "$HOME/parking-transfer/parking.env" /etc/parking-bot/parking.env &&
  sudoedit /etc/parking-bot/parking.env &&
  sudo ./scripts/deploy.sh verify "$HOME/parking-transfer/trial.db"
```

Сверьте три счётчика с выводом старой VPS для этого снимка. Успешная проверка также подтверждает путь к базе в конфигурации сервера. `verify` проверяет копию под пользователем службы, не устанавливает её на место рабочей базы и не вызывает Telegram API. Действительность токена проверяется при запуске. Старая служба продолжает работать.

### Сначала обновить старую VPS

Чтобы проверить исправления отдельно от смены сервера, после успешной репетиции выполните на **старой VPS** `sudo ./scripts/deploy.sh update`. Это отдельный короткий перезапуск. Скрипт проверит базу, сделает ещё один снимок и сохранит предыдущий бинарник. Убедитесь, что в журнале есть `bot started` и работает `/parking`. Старый unit и расположение данных останутся прежними. Если обновление уже установлено, переходите к переключению.

## 3. Переключение

На **старой VPS** выключите автозапуск, дождитесь остановки и сделайте **новый** снимок. Проверьте, что нет другого процесса с тем же токеном.

```bash
sudo systemctl disable --now parking-bot.service &&
  test "$(sudo systemctl show -p ActiveState --value parking-bot.service)" = inactive &&
  snap=$(sudo ./scripts/deploy.sh backup) &&
  sudo install -m 600 -o "$(id -un)" -g "$(id -gn)" \
    "$snap" "$HOME/parking-transfer/final.db" &&
  (cd "$HOME/parking-transfer" && sha256sum final.db > final.db.sha256)
```

На **рабочей машине** передайте только финальный снимок и контрольную сумму.

```bash
scp -3 old-vps:parking-transfer/final.db old-vps:parking-transfer/final.db.sha256 new-vps:parking-transfer/
```

На **новой VPS** восстановите базу. Команда откажется перезаписывать рабочий файл или существующие журналы.

```bash
(cd "$HOME/parking-transfer" && sha256sum --check --strict final.db.sha256) &&
  sudo ./scripts/deploy.sh restore "$HOME/parking-transfer/final.db" &&
  sudo ./scripts/deploy.sh check
```

Сверьте счётчики **с финальным снимком**. При совпадении запустите новую службу.

```bash
sudo systemctl start parking-bot.service
sudo systemctl is-active parking-bot.service
sudo journalctl -u parking-bot.service -n 30 --no-pager
```

В Telegram проверьте `/parking`, дату, список мест, сохранённые брони и кнопку обновления. Если есть свободное тестовое место и запись открыта, проверьте бронь и отмену своей записи. Старые кнопки записи и отмены потребуют обновить список. При ошибке 409 проверьте второй экземпляр и webhook. При ошибке 401 проверьте токен.

После успешной проверки включите автозапуск на **новой VPS**.

```bash
sudo systemctl enable parking-bot.service
sudo systemctl is-enabled parking-bot.service
```

## 4. Откат

**Всегда сначала остановите новую службу** и проверьте её состояние.

```bash
sudo systemctl disable --now parking-bot.service
sudo systemctl show parking-bot.service -p ActiveState -p UnitFileState
```

Если новая служба не принимала изменений, исходная база на старой VPS остаётся актуальной. Запустите там `sudo systemctl enable --now parking-bot.service` и проверьте `/parking`.

Если на новом сервере могли появиться записи или отмены, даже при совпадающем числе бронирований, сначала верните актуальную базу. На **новой VPS** после остановки выполните команды.

```bash
snap=$(sudo ./scripts/deploy.sh backup) &&
  sudo install -m 600 -o "$(id -un)" -g "$(id -gn)" \
    "$snap" "$HOME/parking-transfer/return.db" &&
  (cd "$HOME/parking-transfer" && sha256sum return.db > return.db.sha256)
```

На **рабочей машине** верните снимок и сумму.

```bash
scp -3 new-vps:parking-transfer/return.db new-vps:parking-transfer/return.db.sha256 old-vps:parking-transfer/
```

На **старой VPS** подтвердите остановку службы и проверьте снимок перед заменой данных.

```bash
test "$(sudo systemctl show -p ActiveState --value parking-bot.service)" = inactive &&
  (cd "$HOME/parking-transfer" && sha256sum --check --strict return.db.sha256) &&
  sudo ./scripts/deploy.sh verify "$HOME/parking-transfer/return.db"
```

Только после проверки переместите старую базу **вместе с журналами** в отдельный каталог. Команды рассчитаны на исходный путь `/opt/parking-bot/parking.db`. Схема базы в этой версии совместима с прежней.

```bash
sudo bash -ec '
  test "$(systemctl show -p ActiveState --value parking-bot.service)" = inactive
  cd /opt/parking-bot
  saved=$(mktemp -d ./before-return.XXXXXXXX)
  for file in parking.db parking.db-wal parking.db-shm parking.db-journal; do
    if test -e "$file"; then mv -- "$file" "$saved/"; fi
  done
' &&
  sudo ./scripts/deploy.sh restore "$HOME/parking-transfer/return.db" &&
  sudo systemctl enable --now parking-bot.service
```

Проверьте актуальные брони в Telegram. Если токен менялся при переезде, заранее обновите его на возвращаемой VPS.

## 5. После переключения

Проверьте резервное копирование на действующем сервере и сохраните независимую проверенную копию вне VPS. Удалите временные копии конфигурации и базы из каталогов передачи на обеих машинах. После завершения окна отката отзовите доступ старой машины к секретам, уберите с неё чувствительные данные и проверьте, что старый бот не стартует после перезагрузки.
