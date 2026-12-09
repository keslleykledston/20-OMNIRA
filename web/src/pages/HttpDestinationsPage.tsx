import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Card, Drawer, EmptyState, ErrorState, Input, PermissionState, Skeleton } from '../components/primitives'
import { Notice } from '../components/attendance/AttendanceFrame'
import { SettingsShell, SETTINGS_SECTIONS } from '../components/SettingsShell'
import { flowErrorBody, flowsAPI, type HTTPDestination, type HTTPDestinationInput } from '../lib/flows'
import { getTenantId } from '../lib/session'
import { useAccess } from '../lib/useAccess'

// Configurações > Integrações > Destinos HTTP dos fluxos (ADR-0019 adendo). Só o administrador da empresa (integration.manage) cadastra
// os endereços que o nó "Chamada HTTP" pode chamar. A credencial é só escrita: o servidor a guarda cifrada e nunca a devolve. Liberar
// endereços de rede privada não é feito aqui: é configuração do operador da plataforma.

type Kind = HTTPDestination['auth_kind']

const KIND_LABEL: Record<Kind, string> = { none: 'Sem credencial', bearer: 'Token (Bearer)', basic: 'Usuário e senha (Basic)', header: 'Chave em cabeçalho' }
const PORTS = ['', '80', '443', '8080', '8443']

const selectCls = 'w-full rounded-control border border-border-subtle bg-surface px-3 py-2 text-sm text-text-primary focus-visible:ring-2 focus-visible:ring-accent-primary'

function hostOf(raw: string): string {
  try {
    return new URL(raw).hostname.toLowerCase()
  } catch {
    return ''
  }
}

// A local check that mirrors the server's (which stays the judge): http(s), a host, no credentials, query or fragment, an allowed port.
export function destinationURLProblem(raw: string): string | null {
  let u: URL
  try {
    u = new URL(raw)
  } catch {
    return 'Informe um endereço completo, como https://erp.suaempresa.com.br/api'
  }
  if (u.protocol !== 'https:' && u.protocol !== 'http:') return 'Use http:// ou https://'
  if (u.username || u.password) return 'Não coloque usuário ou senha no endereço: use o campo Credencial'
  if (u.search || u.hash) return 'Sem ? ou # no endereço base: parâmetros ficam no nó do fluxo'
  if (!PORTS.includes(u.port)) return 'Porta não permitida (use 80, 443, 8080 ou 8443)'
  return null
}

function errorText(err: unknown): string {
  const b = flowErrorBody(err)
  if (b.error === 'name_taken') return 'Já existe um destino com este nome.'
  if (b.error === 'forbidden') return 'Só o administrador da empresa pode alterar destinos.'
  if (b.error === 'unavailable') return 'A plataforma não está configurada para guardar credenciais. Fale com o responsável pela plataforma.'
  return b.detail || 'Não foi possível salvar o destino.'
}

function DestinationForm({ current, onDone }: { current?: HTTPDestination; onDone: () => void }) {
  const tenantId = getTenantId()
  const qc = useQueryClient()
  const [name, setName] = useState(current?.name ?? '')
  const [baseURL, setBaseURL] = useState(current?.base_url ?? '')
  const [kind, setKind] = useState<Kind>(current?.auth_kind ?? 'none')
  const [header, setHeader] = useState(current?.auth_header ?? '')
  const [secret, setSecret] = useState('')
  const [active, setActive] = useState(current?.active ?? true)
  const [error, setError] = useState<string | null>(null)

  const urlProblem = baseURL.trim() ? destinationURLProblem(baseURL.trim()) : null
  // a stored credential follows its destination: it is kept only while the kind and the server stay the same
  const keeps = !!current?.has_secret && kind === current.auth_kind && hostOf(baseURL.trim()) === hostOf(current.base_url)
  const hostChanged = !!current?.has_secret && kind !== 'none' && kind === current.auth_kind && hostOf(baseURL.trim()) !== hostOf(current.base_url)
  const needsSecret = kind !== 'none' && !secret && !keeps
  const basicBad = kind === 'basic' && !!secret && !secret.includes(':')
  const headerBad = kind === 'header' && !/^[A-Za-z0-9][A-Za-z0-9-]{0,63}$/.test(header)
  const valid = name.trim().length > 0 && baseURL.trim().length > 0 && !urlProblem && !needsSecret && !basicBad && !headerBad

  const save = useMutation({
    mutationFn: () => {
      const body: HTTPDestinationInput = { name: name.trim(), base_url: baseURL.trim(), auth_kind: kind, auth_header: kind === 'header' ? header : null, active }
      if (kind !== 'none' && secret) body.secret = secret
      return current ? flowsAPI.updateHTTPDestination(current.id, body) : flowsAPI.createHTTPDestination(body)
    },
    onSuccess: () => {
      void qc.invalidateQueries({ queryKey: ['flow-http-destinations', tenantId] })
      onDone()
    },
    onError: (e) => setError(errorText(e)),
  })

  return (
    <form className="space-y-4" onSubmit={(e) => { e.preventDefault(); if (valid) save.mutate() }}>
      <Notice tone="info">Um destino permitido para os fluxos: o nó “Chamada HTTP” só consegue chamar endereços cadastrados aqui, e só acrescenta o caminho. Quem edita fluxos escolhe o destino, mas não vê nem altera o endereço ou a credencial.</Notice>
      {error && <ErrorState title="Não foi possível salvar" message={error} isDismissible onDismiss={() => setError(null)} />}
      <Input label="Nome" value={name} maxLength={80} placeholder="ERP da empresa" onChange={(e) => setName(e.target.value)} />
      <Input label="Endereço base" value={baseURL} maxLength={500} placeholder="https://erp.suaempresa.com.br/api" error={urlProblem ?? undefined}
        helperText={urlProblem ? undefined : 'Servidor e caminho base. Endereços internos (localhost, 127.0.0.1, 169.254.169.254) são recusados; endereços de rede privada só funcionam se o responsável pela plataforma liberar.'}
        onChange={(e) => setBaseURL(e.target.value)} />
      <div>
        <label htmlFor="dest-kind" className="mb-1 block text-xs font-medium text-text-secondary">Credencial</label>
        <select id="dest-kind" className={selectCls} value={kind} onChange={(e) => setKind(e.target.value as Kind)}>
          {(Object.keys(KIND_LABEL) as Kind[]).map((k) => <option key={k} value={k}>{KIND_LABEL[k]}</option>)}
        </select>
      </div>
      {kind === 'header' && (
        <Input label="Nome do cabeçalho" value={header} placeholder="X-Api-Key" error={header && headerBad ? 'Só letras, números e hífen' : undefined} onChange={(e) => setHeader(e.target.value)} />
      )}
      {kind !== 'none' && (
        <Input label="Segredo" type="password" autoComplete="new-password" value={secret}
          placeholder={kind === 'basic' ? 'usuario:senha' : kind === 'bearer' ? 'o token' : 'o valor da chave'}
          error={basicBad ? 'Use usuario:senha' : hostChanged && !secret ? 'Mudou o servidor: digite a credencial de novo (ela só vai para o servidor dono dela).' : undefined}
          helperText={keeps ? 'Deixe vazio para manter a credencial guardada. Ela nunca é mostrada de novo.' : 'Guardada cifrada. Depois de salva, não aparece mais em lugar nenhum.'}
          onChange={(e) => setSecret(e.target.value)} />
      )}
      <label className="flex items-center gap-2 text-sm text-text-primary">
        <input type="checkbox" checked={active} onChange={() => setActive(!active)} /> Ativo (pode ser usado pelos fluxos)
      </label>
      {!active && current && <p className="text-xs text-text-tertiary">Fluxos publicados que usam este destino passam a seguir a saída “erro” do nó; um fluxo novo não pode ser publicado com ele.</p>}
      <div className="flex justify-end gap-2">
        <Button variant="secondary" type="button" onClick={onDone}>Cancelar</Button>
        <Button type="submit" isLoading={save.isPending} disabled={!valid}>Salvar destino</Button>
      </div>
    </form>
  )
}

function isNotEnabled(err: unknown): boolean {
  return (err as { response?: { status?: number } })?.response?.status === 404
}

export default function HttpDestinationsPage() {
  const tenantId = getTenantId()
  const access = useAccess()
  const read = access.can('integration.read') || access.can('flow.view')
  const manage = access.can('integration.manage')
  const [editing, setEditing] = useState<HTTPDestination | 'new' | null>(null)
  const list = useQuery({ queryKey: ['flow-http-destinations', tenantId], queryFn: flowsAPI.httpDestinations, enabled: read, retry: false })
  const section = SETTINGS_SECTIONS.find((s) => s.key === 'integrations')
  const disabled = list.isError && isNotEnabled(list.error)
  const title = editing === 'new' ? 'Novo destino HTTP' : 'Editar destino HTTP'
  return (
    <SettingsShell sections={SETTINGS_SECTIONS} subsections={section?.subsections} title="Destinos HTTP dos fluxos"
      description="Endereços que o nó “Chamada HTTP” do construtor de fluxos pode chamar. Cada destino é um destino permitido para os fluxos da empresa, com sua credencial guardada pela plataforma."
      actions={manage && !disabled ? <Button onClick={() => setEditing('new')}>+ Novo destino</Button> : undefined}>
      {!access.isLoading && !read ? (
        <PermissionState message="Você não tem permissão para ver os destinos HTTP dos fluxos." />
      ) : (
        <div className="space-y-4">
          {list.isLoading && <Skeleton className="h-24" />}
          {disabled && <EmptyState title="Recurso não habilitado neste ambiente" description="O construtor de fluxos está desligado. Peça ao responsável pela plataforma para habilitá-lo." />}
          {list.isError && !disabled && <ErrorState message="Não foi possível carregar os destinos." action={{ label: 'Tentar novamente', onClick: () => { void list.refetch() } }} />}
          {list.data && list.data.length === 0 && <EmptyState title="Nenhum destino cadastrado" description={manage ? 'Cadastre o endereço de um sistema (ERP, API própria) para que os fluxos possam consultá-lo.' : 'O administrador da empresa ainda não cadastrou destinos.'} />}
          <div className="grid gap-3">
            {list.data?.map((d) => (
              <Card key={d.id} padding="compact" aria-label={`Destino ${d.name}`}>
                <div className="flex flex-wrap items-start justify-between gap-3">
                  <div className="min-w-0">
                    <h2 className="text-base font-semibold text-text-primary">{d.name} <Badge size="sm" variant={d.active ? 'success' : 'default'}>{d.active ? 'Ativo' : 'Inativo'}</Badge></h2>
                    <p className="break-all text-sm text-text-secondary">{d.base_url}</p>
                    <p className="text-xs text-text-tertiary">{KIND_LABEL[d.auth_kind]}{d.auth_kind === 'header' && d.auth_header ? ` (${d.auth_header})` : ''}{d.auth_kind !== 'none' ? (d.has_secret ? ' · credencial guardada' : ' · sem credencial') : ''}</p>
                  </div>
                  {manage && <Button size="sm" variant="secondary" onClick={() => setEditing(d)}>Editar</Button>}
                </div>
              </Card>
            ))}
          </div>
          <Drawer open={!!editing} title={title} onClose={() => setEditing(null)} size="lg">
            {editing && (
              <div className="px-6 pb-8 pt-5">
                <h2 className="mb-5 pr-10 text-lg font-semibold text-text-primary">{title}</h2>
                <DestinationForm key={editing === 'new' ? 'new' : editing.id} current={editing === 'new' ? undefined : editing} onDone={() => setEditing(null)} />
              </div>
            )}
          </Drawer>
        </div>
      )}
    </SettingsShell>
  )
}
