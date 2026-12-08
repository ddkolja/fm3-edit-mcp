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

Сервер уже добавлен; в новой сессии доступны 12 инструментов `fm3_*`.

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
```

## Важно: эксклюзивный порт

FM3 — не USB-MIDI устройство, а USB-CDC serial (`/dev/tty.usbmodem*`).
Порт монопольный: пока FM3-Edit или Fractal-Bot подключены, сервер возвращает
`DEVICE_BUSY` с именем держателя. Сервер **не** убивает чужие процессы.

## Тесты

```sh
go test ./internal/...        # кодек, syx-движок, сессия, MCP handshake
go test -fuzz=FuzzParse ./internal/sysex -fuzztime=20s
```

Эмулятор FM3 находится в `internal/emulator`: отвечает на fn=0x03/0x43 теми же
фреймами, что живое устройство, принимает host→device дамп (`0x77/0x78/0x79`) и
коммитит слот только по STORE — как и FM3. Тестовые фикстуры в
`internal/mcpserver/testdata/` — реальные дампы с железа.
