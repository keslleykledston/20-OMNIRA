import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Button, Card, CardBody, CardHeader, Input } from '../primitives'
import {
  ATTENDANCE_HEADER_MAX,
  ATTENDANCE_NAME_MAX,
  attendanceHeaderAPI,
  attendanceHeaderErrorMessage,
  cleanAttendanceLine,
  isAttendanceHeaderAbsent,
  previewAttendanceHeader,
  type AttendanceHeader,
} from '../../lib/attendanceHeader'
import { getTenantId } from '../../lib/session'

type Note = { kind: 'ok' | 'error'; text: string } | null

// Cabeçalho de atendimento (E1.3): o que o cliente lê acima de cada texto enviado por uma pessoa no WhatsApp conectado por QR code.
// Cada pessoa define o próprio nome de atendimento; a linha da empresa e o liga/desliga são do administrador (o servidor recusa os demais).
export default function AttendanceHeaderCard() {
  const tenantId = getTenantId()
  const queryClient = useQueryClient()
  const key = ['attendance-header', tenantId]
  const { data, isLoading, isError, error } = useQuery({ queryKey: key, queryFn: attendanceHeaderAPI.get, retry: false })

  const [nameDraft, setNameDraft] = useState<string | null>(null)
  const [headerDraft, setHeaderDraft] = useState<string | null>(null)
  const [enabledDraft, setEnabledDraft] = useState<boolean | null>(null)
  const [nameNote, setNameNote] = useState<Note>(null)
  const [companyNote, setCompanyNote] = useState<Note>(null)

  const store = (next: AttendanceHeader) => queryClient.setQueryData(key, next)
  const saveName = useMutation({
    mutationFn: attendanceHeaderAPI.setMyName,
    onSuccess: (next) => {
      store(next)
      setNameDraft(null)
      setNameNote({ kind: 'ok', text: next.my_name ? 'Nome de atendimento salvo.' : 'Nome removido: volta a valer o nome do seu cadastro.' })
    },
    onError: (err) => setNameNote({ kind: 'error', text: attendanceHeaderErrorMessage(err) }),
  })
  const saveCompany = useMutation({
    mutationFn: attendanceHeaderAPI.update,
    onSuccess: (next) => {
      store(next)
      setHeaderDraft(null)
      setEnabledDraft(null)
      setCompanyNote({ kind: 'ok', text: next.enabled ? 'Cabeçalho ligado.' : 'Cabeçalho desligado.' })
    },
    onError: (err) => setCompanyNote({ kind: 'error', text: attendanceHeaderErrorMessage(err) }),
  })

  if (isError && isAttendanceHeaderAbsent(error)) return null

  const name = nameDraft ?? data?.my_name ?? ''
  const header = headerDraft ?? data?.header ?? ''
  const enabled = enabledDraft ?? data?.enabled ?? false
  const cleanName = cleanAttendanceLine(name)
  const cleanHeader = cleanAttendanceLine(header)
  const nameTooLong = cleanName.length > ATTENDANCE_NAME_MAX
  const headerTooLong = cleanHeader.length > ATTENDANCE_HEADER_MAX
  const nameDirty = cleanName !== (data?.my_name ?? '')
  const companyDirty = cleanHeader !== (data?.header ?? '') || enabled !== (data?.enabled ?? false)
  const effectiveName = cleanName || data?.my_default_name || ''

  return (
    <Card>
      <CardHeader>
        <h2 className="text-base font-semibold text-text-primary">Cabeçalho de atendimento</h2>
      </CardHeader>
      <CardBody>
        <p className="mb-4 text-sm text-text-secondary">
          Identifica quem está atendendo em cada texto enviado por uma pessoa no WhatsApp conectado por QR code, em grupo e em conversa privada.
          Avisos automáticos, aplicações externas e o canal oficial da Meta saem sem cabeçalho. Na conversa o texto aparece como foi digitado.
        </p>
        {isLoading ? (
          <p className="text-sm text-text-tertiary">Carregando…</p>
        ) : isError || !data ? (
          <p role="alert" className="text-sm text-status-danger">Não foi possível carregar o cabeçalho de atendimento. Recarregue a página.</p>
        ) : (
          <div className="flex flex-col gap-6">
            <form
              className="flex flex-col gap-3"
              onSubmit={(e) => {
                e.preventDefault()
                if (!nameDirty || nameTooLong) return
                setNameNote(null)
                saveName.mutate(cleanName)
              }}
            >
              <Input
                id="attendance-name"
                label="Seu nome de atendimento"
                value={name}
                maxLength={80}
                disabled={saveName.isPending}
                placeholder={data.my_default_name}
                onChange={(e) => {
                  setNameDraft(e.target.value)
                  setNameNote(null)
                }}
                helperText={`Até ${ATTENDANCE_NAME_MAX} caracteres, sem * _ ~ e crase. Vazio, vale o nome do seu cadastro${data.my_default_name ? ` (${data.my_default_name})` : ''}.`}
              />
              {nameTooLong && <p role="alert" className="text-sm text-status-danger">O nome passa de {ATTENDANCE_NAME_MAX} caracteres.</p>}
              {nameNote && (
                <p role={nameNote.kind === 'error' ? 'alert' : 'status'} className={`text-sm ${nameNote.kind === 'error' ? 'text-status-danger' : 'text-status-success'}`}>
                  {nameNote.text}
                </p>
              )}
              <div>
                <Button type="submit" isLoading={saveName.isPending} disabled={!nameDirty || nameTooLong || saveName.isPending}>
                  Salvar meu nome
                </Button>
              </div>
            </form>

            <form
              className="flex flex-col gap-3 border-t border-border-subtle pt-5"
              onSubmit={(e) => {
                e.preventDefault()
                if (!data.can_manage || !companyDirty || headerTooLong) return
                setCompanyNote(null)
                saveCompany.mutate({ enabled, header: cleanHeader })
              }}
            >
              <label className="flex items-start gap-2 text-sm text-text-primary">
                <input
                  type="checkbox"
                  className="mt-1"
                  checked={enabled}
                  disabled={!data.can_manage || saveCompany.isPending}
                  onChange={(e) => {
                    setEnabledDraft(e.target.checked)
                    setCompanyNote(null)
                  }}
                />
                <span>Enviar o cabeçalho nas mensagens desta empresa</span>
              </label>
              <Input
                id="attendance-company-header"
                label="Cabeçalho da empresa (primeira linha)"
                value={header}
                maxLength={120}
                disabled={!data.can_manage || saveCompany.isPending}
                onChange={(e) => {
                  setHeaderDraft(e.target.value)
                  setCompanyNote(null)
                }}
                helperText={`Até ${ATTENDANCE_HEADER_MAX} caracteres, sem * _ ~ e crase. Vazio, sai só a linha do nome.`}
              />
              {headerTooLong && <p role="alert" className="text-sm text-status-danger">O cabeçalho passa de {ATTENDANCE_HEADER_MAX} caracteres.</p>}
              {companyNote && (
                <p role={companyNote.kind === 'error' ? 'alert' : 'status'} className={`text-sm ${companyNote.kind === 'error' ? 'text-status-danger' : 'text-status-success'}`}>
                  {companyNote.text}
                </p>
              )}
              {data.can_manage ? (
                <div>
                  <Button type="submit" isLoading={saveCompany.isPending} disabled={!companyDirty || headerTooLong || saveCompany.isPending}>
                    Salvar cabeçalho da empresa
                  </Button>
                </div>
              ) : (
                <p className="text-sm text-text-tertiary">Somente administradores alteram o cabeçalho da empresa.</p>
              )}
            </form>

            <div aria-live="polite">
              <p className="mb-1 text-xs font-medium text-text-secondary">{enabled ? 'Como o cliente recebe' : 'Desligado: o cliente recebe só o texto'}</p>
              <pre data-testid="attendance-header-preview" className="whitespace-pre-wrap rounded-lg border border-border-subtle bg-surface-muted px-3 py-2 font-sans text-sm text-text-primary">
                {enabled ? previewAttendanceHeader(cleanHeader, effectiveName, 'Bom dia, já estamos verificando.') : 'Bom dia, já estamos verificando.'}
              </pre>
            </div>
          </div>
        )}
      </CardBody>
    </Card>
  )
}
