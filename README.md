# FM3 EDIT MCP

Самостоятельный MCP-сервер на Go для прямого управления Fractal Audio FM3 по
USB-CDC serial. Без FM3-Edit, без эмуляции GUI, без Node/Python в рантайме.

## Состояние

- Транспорт, SysEx-кодек, чтение stored-пресета и edit buffer — **проверено на
  железе** (FM3, прошивка 13.00, macOS arm64): прочитан слот 200 → 24 680 байт,
  8 чанков × 3 074 байта, контрольные суммы совпадают.
- Запись файла в слот — **проверено на железе** (fw 13.00): дамп адресуется
  edit buffer (`7F 7F`), кадры берутся из дампа как есть, устройство
  подтверждает каждый кадр `64 [fn] 00`, затем STORE и readback
  (`raw_equal=true` на слоте 511, обратная запись `<EMPTY>` тоже).
- MCP-путь записи (v0.2.0): `fm3_prepare_save` (бэкап + SHA-256 пины) →
  `fm3_save_preset`. Перед STORE сверяется хеш edit buffer; если загрузка
  проигнорирована — `UPLOAD_INERT`, STORE не отправляется, слот не трогается.
  Проверено на живом FM3 (отказ) и на эмуляторе (полный цикл с readback).
- Скорость и пресетные сценарии: пейсинг 512 Б / 2 мс / 8, адаптивные
  таймауты (HeaderProbe 200 мс, AckTimeout 750 мс, Settle 100 мс), STORE через
  polling вместо слепой паузы, отказ от неполного дампа
  (`DEVICE_INCOMPLETE_DUMP`), пропуск загрузки, если буфер уже совпадает
  (`load_mode=skipped_identical`), один ограниченный ретрай ACK
  (`LoadResult.retries`). Загрузка пресета: 1676 мс → ~250 мс.

## Сборка

```sh
cd /Users/nikolai/Coding/fm3-edit-mcp
go build -o bin/fm3-edit-mcp ./cmd/fm3-edit-mcp
go build -o bin/fm3ctl ./cmd/fm3ctl
```

Go 1.27.4. Зависимости зафиксированы в `go.mod`:
`modelcontextprotocol/go-sdk v1.9.1`, `go.bug.st/serial v1.8.0`, `gopkg.in/yaml.v3`.

## Установка в Hermes

```sh
hermes -p ainik mcp add fm3 --command /Users/nikolai/Coding/fm3-edit-mcp/bin/fm3-edit-mcp
```

Сервер уже добавлен; в новой сессии доступны 18 инструментов `fm3_*`.
Новые: `fm3_list_params` / `fm3_list_commands` (каталог параметров и реестр
команд, только чтение), `fm3_apply_recipe` (рецепт к слоту; по умолчанию только диф,
`dry_run:false` — запись), `fm3_create_from_donor` (пресет из донора, dry-run по
умолчанию, `apply:true` — запись), `fm3_backup_slots` / `fm3_restore_slots`
(диапазон слотов, `internal/backup`).

Их выдача содержит тайминги (например `readback_ms`). Разбивку загрузки по
фазам (`probe_ms`, `ack_ms`, `pacing_ms`, `settle_ms`) печатает
`fm3ctl write FILE SLOT --timings`, пейсинг перебирает `fm3ctl bench pacing`,
а `bash scripts/bench.sh --dry-run` показывает полный набор команд замера;
реальный прогон дописывает сырой лог в `docs/PERF.md`.

## CLI (для отладки без MCP)

```sh
./bin/fm3ctl status
./bin/fm3ctl diag
./bin/fm3ctl validate "/path/to/preset.syx"
./bin/fm3ctl dump 200 /tmp/slot200.syx
./bin/fm3ctl edit-buffer
./bin/fm3ctl clone /tmp/slot200.syx 199    # запись пресета в слот (с readback)
./bin/fm3ctl settype <eid> <type>          # тип ампа
./bin/fm3ctl setparam <eid> <param> <val>  # непрерывная ручка (display/10)
./bin/fm3ctl store <slot>
./bin/fm3ctl patch FILE --recipe R.json --out OUT.syx   # офлайн, без устройства
./bin/fm3ctl create --from 200 --recipe R.json --to 199  # dry-run по умолчанию
./bin/fm3ctl create --from 200 --recipe R.json --to 199 --apply
./bin/fm3ctl backup ./bak --slots 195-205 --resume
./bin/fm3ctl restore ./bak --apply
./bin/fm3ctl write FILE.syx 511 --timings   # запись файла в слот + фазы
./bin/fm3ctl bench pacing                  # перебор пейсингов загрузки
./bin/fm3ctl inspect FILE.syx              # метаданные дампа в JSON
```

`create` собирает пресет из донора: берёт слот (или `--file F.syx`), применяет
рецепт и с `--apply` пишет результат в целевой слот; без `--apply` печатает план
и ничего не трогает.

## Рецепт (JSON)

Рецепт — плоский набор правок поверх донора. `patch` применяет его офлайн и
пишет новый `.syx`, `create` — сразу в слот.

```json
{
  "name": "Lead Test",
  "amp": { "channel": 0, "type": "USA MK IIC+ Bright", "drive": 6 },
  "params": [
    { "block": "Drive", "channel": 0, "knob": "drive", "value": 6.5 }
  ],
  "scenes": [
    { "scene": 1, "name": "Battery (Rhy)", "channels": { "amp": "B" }, "bypass": { "drive": true } }
  ]
}
```

Поля необязательны; пустой рецепт (или только `name`) тоже валиден. Каналы —
`0..3` (A–D), сцены — `0..7`; `amp.*` и легаси-`index` — display `0..10`, а `value`
в `knob`-пути — в реальных единицах каталога (мс, %, дБ, Гц; `0..10` только у ручек Drive/Amp).
`amp.type` меняет модель ампа (effect 58, `sub 0x09`), `amp.drive` — ручка
drive активного канала. `params` адресуют параметр **по имени ручки** из
каталога (`block`, `channel`, `knob`, `value`) — это основной путь для не-амповых
блоков; легаси-путь по индексу (`block`, `channel`, `index`) остался, но на fw 13
не видит Delay (89 колонок) и Drive (44): для них он даёт `BLOCK_NOT_FOUND`.
`knob` и `index` вместе — `AMBIGUOUS_PARAM`. Парсер строгий: неизвестное поле,
хвостовые данные или значение вне диапазона — ошибка, а не тихий no-op.

`scenes[].name` пишет имя сцены в таблицу тела пресета (восемь ячеек по 32
байта с `0x04`, ASCII, до 31 видимого символа, добивка пробелами и NUL).
Длиннее 31 символа или не-ASCII — ошибка, а не обрезка. `fm3ctl inspect`
печатает эту таблицу как `scene_names`.

Офлайн-сборка без устройства: `fm3ctl patch donor.syx --recipe r1.json --out
s1.syx` и далее по цепочке, каждый прогон — поверх предыдущего выхода.
`recipe.amp` адресует ОДИН канал, поэтому четыре канала = четыре прогона.

## Каталог параметров

`internal/catalog` — 625 строк / 9 семейств блоков (Amp, Cab, Reverb, Delay,
Drive, Pitch, PEQ, GEQ, Gate): `block`, `knob`, `param_id` (индекс слова в теле
== id каталога), единица, диапазон, кодировка (`enum` / `knob10` / `linear` /
`log` / `unknown`). Значение кодируется шкалой 65534: `floor(x*65534+0.5)`,
NaN/±Inf — `VALUE_OUT_OF_RANGE`. Статус строки:

- `verified` — адрес и кодировка подтверждены на железе (пробой, круговой записью
  или считыванием значения с экрана FM3-Edit); доказательство лежит в поле
  `evidence` (`internal/catalog/overlay.json`);
- `address` — адрес подтверждён корпусом пресетов (и кодировка `enum`/`knob10`),
  на железе строка не снималась;
- `unverified` — адрес или кодировка не доказаны. Рецепт по имени такой ручки
  отвергает: `UNCALIBRATED_PARAM: <Блок>.<ручка>`.

Рецепты принимают только `verified` и `address`. Сейчас `verified` — 18 строк
(три `bypassmode`, десять непрерывных Delay/Reverb/Drive, Drive drive/tone/level,
Amp drive/bass), `address` — 136, `unverified` — 471.

```sh
./bin/fm3ctl params [BLOCK] [--usable]          # строки каталога (JSON); --usable — только записываемые по имени
./bin/fm3ctl params read FILE.syx --block Drive  # слова блока из дампа
./bin/fm3ctl commands [--surface cli|mcp]       # реестр команд CLI и MCP
./bin/fm3ctl probeparam --plan plan.json [--start N]  # проба адреса на железе, слот 511
./bin/fm3ctl fingerprint FILE --block B --out OUT.syx # офлайн-пресет «отпечаток» (A = 16384, B = 32767)
```

В MCP каталог и реестр открывают `fm3_list_params` и `fm3_list_commands`.

Данные каталога получены из github.com/TheAndrewStaker/mcp-midi-control
(Apache-2.0) @ 2179fb4; подтверждения с железа — `internal/catalog/overlay.json`,
регенерация — `cmd/gencatalog`.

## Что теперь быстро

Загрузка пресета в edit buffer занимает ~250 мс вместо 1676 мс: кадры идут
порциями по 512 Б с паузой 2 мс, а ожидание ACK — событийное, с таймаутом
750 мс, вместо фиксированного сна на каждый кадр. Кадр дампа — около 1,1 кБ, то
есть три порции, так что паузы между порциями почти не срабатывают. STORE
больше не ждёт 900 мс вслепую — состояние буфера опрашивается до фактической
смены содержимого. Если буфер уже содержит тот же образ, загрузка пропускается
целиком (`load_mode=skipped_identical`), поэтому повторная запись того же
пресета почти бесплатна. Неполный дамп (меньше 8 чанков) отвергается кодом
`DEVICE_INCOMPLETE_DUMP` до отправки на устройство, а потерянный ACK приводит
к одному ограниченному ретраю (`LoadResult.retries`), а не к провалу операции.

## Важно: эксклюзивный порт

FM3 — не USB-MIDI устройство, а USB-CDC serial (`/dev/tty.usbmodem*`).
Порт монопольный: пока FM3-Edit или Fractal-Bot подключены, сервер возвращает
`DEVICE_BUSY` с именем держателя. Сервер **не** убивает чужие процессы.

У одного устройства два узла — `/dev/tty.usbmodemN` (dial-in) и
`/dev/cu.usbmodemN` (call-out), и FM3-Edit открывает именно `cu`. Поэтому
`status`/`diag` проверяют оба узла: иначе порт выглядит свободным, а каждое
открытие падает с `Serial port busy`. Команды `--wait N` (или `FM3_WAIT_PORT=N`)
ждут освобождения порта до N секунд вместо мгновенного отказа: отключить
устройство в редакторе — и команда сама продолжит.

`FM3_ALLOW_SHARED=1` снимает запрет на открытие занятого порта и предпочитает
`cu`-узел. Это единственный режим, в котором линия отвечает при открытом
FM3-Edit: чтение (dump/inspect) идёт стабильно, запись обязана подтверждаться
readback'ом. Опираться на него нельзя: редактор ставит эксклюзивный лок и после
чужой активности перестаёт пускать даже на `cu`.

## Тесты

```sh
go test ./internal/...        # кодек, syx-движок, сессия, MCP handshake
go test -fuzz=FuzzParse ./internal/sysex -fuzztime=20s
```

Опциональные проверки через переменные окружения (без них тесты пропускаются):

- `FM3_REF_DIR=<путь к mcp-midi-control>` — `go test ./cmd/gencatalog -run Regenerate`
  регенерирует каталог и требует байт-в-байт совпадения с `params.json`;
- `FM3_CORPUS_DIR=<каталог с бэкапом .syx>` — сверка каталога с корпусом реальных
  пресетов (адрес == индекс слова, доля enum-значений в допустимом диапазоне).

Эмулятор FM3 находится в `internal/emulator`: отвечает на fn=0x03/0x43 теми же
фреймами, что живое устройство, принимает host→device дамп (`0x77/0x78/0x79`) и
коммитит слот только по STORE — как и FM3. Тестовые фикстуры в
`internal/mcpserver/testdata/` — реальные дампы с железа.

## Замеры

`bash scripts/bench.sh --dry-run` печатает ровно те команды, которые выполнит
реальный прогон (пейсинг, три записи в слот 511, бэкап 195–205, восстановление
слота и проверка, что он снова `<EMPTY>`). Реальный прогон без `--dry-run`
дописывает собственный сырой лог новой датированной секцией в `docs/PERF.md` —
там же лежат исходные замеры пейсинга и таймаутов.
