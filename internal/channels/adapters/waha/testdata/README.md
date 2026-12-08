Payloads de `message`/`message.any` do WAHA (engine GOWS) para conteúdo sem texto nem mídia. Não são capturas de produção
(nenhum WhatsApp real foi usado): seguem o schema público `WAMessage` do WAHA (campos normalizados `location` e `vCards`) e,
em `_data`, o JSON do evento `events.Message` do whatsmeow que o GOWS repassa (`Info` com `SenderAlt`/`PushName`, e `Message`
com os nomes de campo do protobuf `waE2E.Message`: `locationMessage`, `contactMessage`, `contactsArrayMessage`,
`pollCreationMessageV3`, `reactionMessage`, `protocolMessage`, `ephemeralMessage`). Números são fictícios.
