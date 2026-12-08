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
| Загрузка пресета из слота в буфер | `fn=0x01 sub=0x27` (`fm3ctl switch N`) |
| Запись файла в слот | retarget `7F 7F` + покомандный ACK + STORE + readback: `raw_equal=true` (слот 511, fw 13.00) |
| Декодирование контейнера | raw_patch 16 384 Б, decomp 14 846 Б, comp 4 618 Б, CRC-16/CCITT сходится, имя «Metallica MOP» |
| Пересборка контейнера | decode → recompress → CRC → чанки: 24 680 Б, тело байт-в-байт идентично, CRC valid |
| Смена типа ампа | `fn=0x01 sub=0x09`, effect 58, param 6: 83 («5153 100W Red») → 21 («USA MK IIC+»), readback из слота |
| Непрерывные ручки ампа | `fn=0x01 sub=0x52`, `float32(display/10)`: drive канала B → 2.5, presence 0.25 → 2.5, mid 0.35 → 3.5 — readback подтвердил |
| Сцена + канал блока | `fn=0x0C [scene]` → `fn=0x0B [eid][ch]` → STORE: сцены вышли `A A B D C B D A` |
| Каб: банк и номер | effect 62: param 0 = bank (0=FACTORY 1, 1=FACTORY 2, 2=LEGACY, 3=SCRATCHPAD), param 4 = cab index, sub `0x09` |

## Запись пресета на FM3 fw 13.00 (подтверждено на железе)

Порядок, который реально прошивает пресет в слот:

1. Взять дамп `.syx` **в том виде, в каком его отдало устройство** (кадры не пересобирать).
2. Переписать только head: payload `[0x7F, 0x7F, 0x00, 0x40, 0x00]` — адрес edit buffer
   (14-бит 0x3FFF) и пересчитать checksum этого кадра. Кадры `0x78`/`0x79` остаются
   байт-в-байт.
3. Отправить `0x77` head, 8 × `0x78` (payload 3 074 Б: префикс `00 08` + 3 072 упакованных),
   `0x79` footer. FM3 подтверждает **каждый** кадр `64 [fn] 00` (`fn` эхом), другой код — отказ
   (`64 78 11` = image size incorrect). Байты пишутся порциями по 64 с паузой 12 мс каждые 4
   порции: залитый поток FM3 CDC теряет.
4. Отправить STORE `fn=0x01 sub=0x26` — он пишет в слот то, что теперь в буфере.
5. Прочитать слот обратно и сравнить `raw_patch`.

Буфер применяется **асинхронно**: сразу после последнего ACK образ ещё старый. Надо опрашивать
буфер (0x03 → 0x3FFF) до смены хеша, таймаут ~2 с — иначе запись выглядит «инертной» на живой
установке и проходит секундой позже.

Проверено: `fm3_save_preset` → `status=verified_by_readback`, `raw_equal=true`,
`body_equal=true`, `crc_valid=true`, имя совпало; обратная запись `<EMPTY>` тоже прошла с
`raw_equal=true`.

### Почему не работало раньше (измеренные грабли)

| Ошибка | Что видит устройство |
|---|---|
| Дамп адресован слоту (`head[0..1] = slot`), а не `7F 7F` | принимает байты молча, буфер не меняется |
| Кадры `0x78` пересобраны из `raw_patch` с префиксом «номер чанка» (`00 00`, `01 00`, ...) | `64 78 11` = MIDI_ERROR_IMAGE_SIZE_INCORRECT на первом же чанке |
| Проверка результата чтением `fn=0x43` | отдаёт другую, гораздо большую структуру (64 тела × 3 074), загрузку не отражает |
| Проверка результата чтением `fn=0x03` по адресу `0x3FFF` | честно показывает образ буфера, head `7F 00 00 40 00` — этим и надо проверять |

## MCP: путь записи (v0.2.0)

`fm3_prepare_save {target_slot, source, dir}` — проверяет source `.syx` (CRC, 8 чанков, непустой), читает целевой слот, пишет бэкап `pre-save-slotNNN-*.syx`, возвращает план с именами пресетов и двумя SHA-256 (source и target).

`fm3_save_preset {token}` — заново проверяет source и target по хешам (расхождение → `STATE_CHANGED`), грузит дамп в edit buffer через `7F 7F` с покомандными ACK, сверяет хеш буфера до/после (не изменился → `UPLOAD_INERT`, STORE не отправляется), затем STORE + readback с сравнением `raw_patch`.

Статус MCP-пути: полный цикл проверен **на живом FM3 fw 13.00** (слот 511: `verified_by_readback`,
`raw_equal=true`, затем возврат `<EMPTY>` тем же путём тоже с `raw_equal=true`) и на эмуляторе
(`TestSaveRoundTripOnEmulator`, `TestSaveRefusesChangedDevice`, `TestSaveRefusesChangedSource`,
`TestSaveRefusesInertUpload`, `TestSaveNeverClaimsUnverifiedSuccess`, `TestNoStoreNoChange`,
`TestDumpSummaryReportsRealCounters`).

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
- Сценарии/каналы: правка произвольной сцены с переключением и возвратом.
- Банки: чтение и восстановление целого банка по слотам.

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
