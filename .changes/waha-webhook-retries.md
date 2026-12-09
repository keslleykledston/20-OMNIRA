# WAHA: tentativas de reentrega de webhooks

Novas sessões criadas pelo OMNIRA configuram 15 tentativas com intervalo linear inicial de 2 segundos, conforme o contrato de configuração do WAHA. A sequência ultrapassa o cache de um minuto do limite de armazenamento. Sessões existentes não são alteradas: atualizar sua configuração requer operação manual autorizada. Tentativas são limitadas; falha prolongada ainda pode exigir recuperação de mensagens. Nenhuma sessão de produção foi alterada nem houve validação contra WAHA real.
