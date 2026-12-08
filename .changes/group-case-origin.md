# WIP — origem de ocorrência em grupo

Extensão parcial do servicectx: criação manual de ocorrência pode informar group_id,
com retorno origin_group_id e filtro por grupo. Não depende de IA; exige acesso direto,
service.create e group.read. Hub e associação simultânea a sessão são recusados.

NÃO VALIDADO em PostgreSQL: migration 000208, políticas e triggers exigem testes reais,
HTTP/OpenAPI e up/down/up antes de implantação. Ainda não há interface operacional.
Rollback remove vínculos de origem e requer backup; preferir forward-fix após uso.
