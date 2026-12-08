# CAPABILITIES — проверено / экспериментально / не поддерживается

Обновлено по результатам работы на живом FM3 (прошивка 13.00, macOS arm64) и на эмуляторе.

## Hardware verified

| Что | Как проверено |
|---|---|
| SysEx-кадры Fractal gen-3 | ребилд захваченных кадров байт-в-байт, checksum XOR-7 |
| Чтение stored-пресета `fn=0x03` | `fm3ctl dump 200` → 24 680 байт, 8 чанков × 3 074, slot в head = 200 |
| Чтение edit buffer `fn=0x43` | `fm3ctl edit-buffer` → head `0x51` + 64 кадра `0x52` |
| Разбор `.syx` вендора | `419_TC Metal Legends II - 1.syx`: 8 чанков, 24 592 байта тела, ребилд идентичен |
| Отказ от прошивок | `fm3_dsp_rel_13p00.syx` отвергается как не-пресет |
| Детект занятого порта | `fm3ctl status` показывает держателя через `lsof` |
| STORE пресета в слот | `fn=0x01 sub=0x26` пишет **текущее содержимое edit buffer** в слот: `fm3ctl switch 510` (буфер = `<EMPTY>`) → `fm3ctl store 511` → слот 511 читается как `<EMPTY>` |
| Загрузка пресета из слота в буфер | `fn=0x01 sub=0x27` (`fm3ctl switch N`) — именно этот вызов меняет edit buffer, и только через него содержимое слота попадает в буфер |
| Декодирование контейнера | raw_patch 16 384 Б, decomp 14 846 Б, comp 4 618 Б, CRC-16/CCITT сходится, имя «Metallica MOP» |
| Пересборка контейнера | decode → recompress → CRC → чанки: 24 680 Б, тело байт-в-байт идентично, CRC valid |
| Смена типа ампа | `fn=0x01 sub=0x09`, effect 58, param 6: 83 («5153 100W Red») → 21 («USA MK IIC+»), readback из слота |
| Непрерывные ручки ампа | `fn=0x01 sub=0x52`, `float32(display/10)`: drive канала B → 2.5, presence 0.25 → 2.5, mid 0.35 → 3.5 — readback подтвердил |
| Сцена + канал блока | `fn=0x0C [scene]` → `fn=0x0B [eid][ch]` → STORE: сцены вышли `A A B D C B D A` |
| Каб: банк и номер | effect 62: param 0 = bank (0=FACTORY 1, 1=FACTORY 2, 2=LEGACY, 3=SCRATCHPAD), param 4 = cab index, sub `0x09` |

## Запись пресета на FM3 fw 13.00: что реально работает, а что нет

**Загрузка дампа в буфер (`0x77`/`0x78`/`0x79`) не работает.** Измерено на живом устройстве
(`cmd/uploadprobe`): SHA-256 всех 64 тел edit buffer до и после отправки 10 кадров (24 680 Б)
совпадает — устройство принимает байты и молчит, буфер не меняется. Ошибки нет, подтверждения
тоже нет.

**STORE сохраняет то, что лежит в буфере.** `fn=0x01 sub=0x26` пишет текущий буфер в слот.
Поэтому «клон» любого файла на деле копирует в целевой слот то, что было активно в буфере,
а не присланный файл. Проверено: `switch 510` (буфер ← пустой пресет) → `store 511` → слот 511
читается как `<EMPTY>`.

**Буфер меняет только `fn=0x01 sub=0x27`** (`fm3ctl switch N`) — нативная загрузка пресета из
слота. Другого способа положить произвольный файл в буфер пока не найдено.

Следствие для MCP: `fm3_save_preset` снимает хеш edit buffer до и после отправки дампа и, если
хеш не изменился, **не отправляет STORE** и возвращает `UPLOAD_INERT`. Это защищает от тихой
подмены целевого слота чужим пресетом. Проверено на живом FM3: слот 511 остался `<EMPTY>`,
ответ инструмента — `UPLOAD_INERT: the device ignored the preset upload; STORE was not sent...`.

## MCP: путь записи (v0.2.0)

`fm3_prepare_save {target_slot, source, dir}` — проверяет source `.syx` (CRC, 8 чанков, непустой), читает целевой слот, пишет бэкап `pre-save-slotNNN-*.syx`, возвращает план с именами пресетов и двумя SHA-256 (source и target).

`fm3_save_preset {token}` — заново проверяет source и target по хешам (расхождение → `STATE_CHANGED`), отправляет `0x77/0x78/0x79`, сверяет хеш edit buffer до/после (не изменился → `UPLOAD_INERT`, STORE не отправляется), и только затем STORE + readback с сравнением `raw_patch`.

Статус MCP-пути: на живом FM3 fw 13.00 подтверждён отказ (`UPLOAD_INERT`, слот не тронут).
Полный цикл «отправил → сохранил → прочитал равное» проверен только на эмуляторе
(`TestSaveRoundTripOnEmulator`, `TestSaveRefusesChangedDevice`, `TestSaveRefusesChangedSource`,
`TestSaveRefusesInertUpload`, `TestSaveNeverClaimsUnverifiedSuccess`, `TestNoStoreNoChange`,
`TestDumpSummaryReportsRealCounters`). На железе запись произвольного файла пока невозможна —
не найдена команда загрузки буфера.

## Декодер тела пресета (подтверждено на дампе слота 200)

- grid 4×12: eid + route flag, шунты >1000; Amp = **eid 58**, Cab = **eid 62** (критично: старый MCP бил в 62 и правил каб вместо ампа).
- блоки: cols → имя (Amp 144, Cab 106, Delay 88, Reverb 71, Drive 43, ...), параметры со смещения 23 слов.
- каналы по сценам: слово `pos-2` (сцена 1) и `pos+0..6` (сцены 2..8); bypass — `pos+7..14`.
- amp: на канал — type + drive/bass/mid/treble/master/presence/depth/sag.

## Карта параметров ампа (effect 58, fw 13.00)

| Ручка | param id |
|---|---|
| type (модель) | 6 (sub `0x09`, ordinal) |
| drive | 8 |
| bass | 10 |
| mid | 12 |
| treble | 14 |
| master | 16 |
| depth | 38 |
| sag | 44 |
| presence | 46 |

Правило: `param = word_index + 6`. Идентификаторы из xLua/AM4-каталога (drive=7, bass=8) на FM3 **не работают** — они сдвинуты.

## Experimental

| Что | Почему |
|---|---|
| Мультизапрос в одной сессии | протокол не документирован, проверено на эмуляторе |
| Чтение имени пресета из дампа | имя декодируется из чанка 0 (`PresetName`), проверено на файле и на readback |

## Unsupported (подтверждено на практике)

| Что | Причина |
|---|---|
| `cab.type1`, `dynacab_type1`, `dynacab_mic1` через `set_param` | эти имена не соответствуют id на FM3; рабочий путь — param 0/4 (см. выше) |
| Работа параллельно с FM3-Edit | serial монополизирован редактором (`DEVICE_BUSY`) |

## Not tested

- Сцены: имена, bypass, controllers (bypass по сценам есть в теле пресета, но не проверялся записью).
- Резервное копирование банков и восстановление.
- MIDI DIN как альтернативный транспорт.
- Команда загрузки произвольного пресета в edit buffer (кандидат: протокол AxeEdit/FM3-Edit,
  снять захват при импорте пресета редактором).

## MCP tools (12)

`fm3_connect`, `fm3_disconnect`, `fm3_get_connection_status`,
`fm3_get_device_info`, `fm3_diagnostics`, `fm3_read_stored_preset`,
`fm3_export_syx`, `fm3_validate_syx`, `fm3_backup_preset`,
`fm3_prepare_save`, `fm3_save_preset`, `fm3_get_operation_history`.

Пишут на устройство только `fm3_save_preset` (после плана из `fm3_prepare_save`);
`fm3_prepare_save` создаёт лишь файл бэкапа.

## Известные дефекты обёртки, исправленные в 0.2.0

- `fm3_save_preset` всегда возвращал `WRITE_DISABLED` → теперь реальный путь записи с readback.
- `port_busy:true` при собственном открытом порте → добавлено `self_held`, `port_busy` больше не врёт.
- `summary` из нулей при реальных 24 592 Б / 8 чанках → считается из полученных кадров; в выдачу добавлены `name`, `crc_valid`, `raw_bytes`.
- `prepare_save` писал `target_name: "unknown"` → имя берётся из пресета (`PresetName`).
