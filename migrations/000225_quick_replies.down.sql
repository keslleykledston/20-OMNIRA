-- Volta ao schema de 000224: remove a tabela (e com ela políticas, gatilho e índices). As respostas cadastradas são perdidas.
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS quick_replies;
