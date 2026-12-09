import { describe, expect, it, vi } from 'vitest'
import { fireEvent, render, screen } from '@testing-library/react'
import NodeInspector from '../components/flows/NodeInspector'
import { NODE_LABELS, defaultConfig, portsOf } from '../lib/flowModel'
import type { FlowNode } from '../lib/flows'

// ADR-0019 addendum: the HTTP node in the visual editor. The editor only picks a destination the administrator registered; it never
// offers a URL, a host or a secret field.

const node = (config?: Record<string, unknown>): FlowNode => ({ id: 'h', type: 'http_request', position: { x: 0, y: 0 }, config })
const DESTS = [
  { id: 'd1', name: 'ERP', base_url: 'https://erp.example.com/api', active: true },
  { id: 'd2', name: 'Antigo', base_url: 'https://old.example.com', active: false },
]

function setup(n: FlowNode, dests = DESTS) {
  const onConfig = vi.fn()
  render(<NodeInspector node={n} queues={[]} sectors={[]} httpDestinations={dests} subflows={[]} variables={[]} onConfig={onConfig} onDelete={() => {}} />)
  return onConfig
}

describe('Nó Chamada HTTP', () => {
  it('has a label, a default config and success/error (required) + timeout (optional) ports', () => {
    expect(NODE_LABELS.http_request).toBe('Chamada HTTP')
    expect(defaultConfig('http_request')).toEqual({ destination: '', method: 'GET', path: '' })
    expect(portsOf(node(defaultConfig('http_request'))).map((p) => [p.name, p.required])).toEqual([['success', true], ['error', true], ['timeout', false]])
  })

  it('offers only ACTIVE registered destinations and no URL or secret field', () => {
    const onConfig = setup(node({ destination: '', method: 'GET' }))
    const options = Array.from((screen.getByLabelText('Destino') as HTMLSelectElement).options).map((o) => o.value)
    expect(options).toEqual(['', 'd1'])
    expect(screen.queryByLabelText(/url|senha|token|segredo|secret/i)).toBeNull()
    fireEvent.change(screen.getByLabelText('Destino'), { target: { value: 'd1' } })
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'GET' })
  })

  it('says who registers destinations when there is none', () => {
    setup(node({ destination: '', method: 'GET' }), [])
    expect(screen.getByText(/Só o administrador da empresa cadastra destinos/)).toBeInTheDocument()
  })

  it('edits method and path; the body only exists for POST/PUT/PATCH', () => {
    const onConfig = setup(node({ destination: 'd1', method: 'GET' }))
    expect(screen.queryByLabelText('Corpo (JSON)')).toBeNull()
    fireEvent.change(screen.getByLabelText('Caminho'), { target: { value: '/clientes/{{cpf}}' } })
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'GET', path: '/clientes/{{cpf}}' })
    fireEvent.change(screen.getByLabelText('Método'), { target: { value: 'POST' } })
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'POST', body: undefined })
  })

  it('stores the JSON body only when it is a valid object, and keeps the old one while the text is invalid', () => {
    const onConfig = setup(node({ destination: 'd1', method: 'POST', body: { a: 1 } }))
    const body = screen.getByLabelText('Corpo (JSON)')
    fireEvent.change(body, { target: { value: '{"nome": "{{contact.name}}"' } })
    expect(screen.getByText(/JSON inválido/)).toBeInTheDocument()
    expect(onConfig).not.toHaveBeenCalled()
    fireEvent.change(body, { target: { value: '"texto"' } })
    expect(onConfig).not.toHaveBeenCalled()
    fireEvent.change(body, { target: { value: '{"nome": "{{contact.name}}"}' } })
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'POST', body: { nome: '{{contact.name}}' } })
  })

  it('edits query, headers, timeout, status variable and extracted values', () => {
    const onConfig = setup(node({ destination: 'd1', method: 'GET' }))
    fireEvent.click(screen.getByRole('button', { name: 'Adicionar parâmetro' }))
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'GET', query: [{ name: '', value: '' }] })
    fireEvent.click(screen.getByRole('button', { name: 'Adicionar cabeçalho' }))
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'GET', headers: [{ name: '', value: '' }] })
    fireEvent.click(screen.getByRole('button', { name: 'Adicionar dado' }))
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'GET', extract: [{ path: '', variable: '' }] })
    fireEvent.change(screen.getByLabelText('Tempo limite (segundos)'), { target: { value: '8' } })
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'GET', timeout_seconds: 8 })
    fireEvent.change(screen.getByLabelText('Guardar o código de status na variável'), { target: { value: 'http_status' } })
    expect(onConfig).toHaveBeenLastCalledWith({ destination: 'd1', method: 'GET', status_variable: 'http_status' })
  })

  it('keeps a destination that disappeared visible as such instead of silently changing it', () => {
    setup(node({ destination: 'gone', method: 'GET' }))
    expect((screen.getByLabelText('Destino') as HTMLSelectElement).value).toBe('gone')
    expect(screen.getByText('Destino que não existe mais')).toBeInTheDocument()
  })
})
