import axios from 'axios'
import { authHeaders, handleUnauthorized, isUnauthorized } from './session'
import { tenantBase } from './acting'

// Cabeçalho de atendimento (E1.3, migration 000246). Espelha internal/messages/adapters/attendance_header_http.go.
// O texto digitado é gravado como foi escrito; o cabeçalho só existe no que o WhatsApp recebe, então a conversa nunca o mostra duas vezes.

export interface AttendanceHeader {
  enabled: boolean
  header: string
  my_name: string
  my_default_name: string
  can_manage: boolean
}

export const ATTENDANCE_NAME_MAX = 40
export const ATTENDANCE_HEADER_MAX = 60

/** A mesma limpeza do servidor: uma linha só, sem os caracteres de formatação do WhatsApp. */
export function cleanAttendanceLine(raw: string): string {
  return raw
    .replace(/[*_~`]/g, '')
    .replace(/\s+/g, ' ')
    .trim()
}

/** Como a mensagem chega ao cliente: o nome em negrito, uma linha em branco e o texto. Sem nome não há cabeçalho; a linha da empresa não sai mais. */
export function previewAttendanceHeader(name: string, text: string): string {
  const n = cleanAttendanceLine(name)
  if (!n) return text
  return `*${n}*\n\n${text}`
}

async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await fn()).data
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized()
    throw err
  }
}

export const attendanceHeaderAPI = {
  get: () => call<AttendanceHeader>(() => axios.get(`${tenantBase()}/attendance-header`, { headers: authHeaders() })),
  update: (body: { enabled: boolean; header: string }) =>
    call<AttendanceHeader>(() => axios.put(`${tenantBase()}/attendance-header`, body, { headers: authHeaders() })),
  setMyName: (name: string) => call<AttendanceHeader>(() => axios.put(`${tenantBase()}/attendance-header/my-name`, { name }, { headers: authHeaders() })),
}

export function attendanceHeaderErrorMessage(err: unknown): string {
  const status = (err as { response?: { status?: number } })?.response?.status
  if (status === 403) return 'Você não tem permissão para alterar isto.'
  if (status === 422) return 'Confira o limite: o nome tem até 40 caracteres.'
  return 'Não foi possível salvar. Tente novamente.'
}

/** O servidor ainda não tem o recurso (versão anterior): a seção não aparece. */
export function isAttendanceHeaderAbsent(err: unknown): boolean {
  return (err as { response?: { status?: number } })?.response?.status === 404
}
