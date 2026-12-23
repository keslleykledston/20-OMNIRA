import { useState } from 'react'
import { useQuery, useMutation } from '@tanstack/react-query'
import { reportsAPI } from '../lib/api'
import { isDevSurface, UnavailableSurface } from '../components/UnavailableSurface'

export default function ReportsPage() {
  const [selectedTemplate, setSelectedTemplate] = useState<string | null>(null)
  const [generatedReport, setGeneratedReport] = useState<any>(null)

  const { data: templatesData } = useQuery({
    queryKey: ['report-templates'],
    queryFn: async () => {
      const res = await reportsAPI.list()
      return res.data
    }
  })

  const generateMutation = useMutation({
    mutationFn: (templateId: string) =>
      reportsAPI.generate(templateId, { period: 'Setembro 2026' }),
    onSuccess: (data) => {
      setGeneratedReport(data.data)
      setSelectedTemplate(null)
    }
  })

  const exportMutation = useMutation({
    mutationFn: (format: 'json' | 'csv') => {
      if (format === 'json') {
        return reportsAPI.exportJSON(generatedReport.id)
      } else {
        return reportsAPI.exportCSV(generatedReport.id)
      }
    },
    onSuccess: (data, format) => {
      const filename = `report-${Date.now()}.${format}`
      const element = document.createElement('a')
      element.setAttribute('href', `data:text/plain;charset=utf-8,${encodeURIComponent(data.data)}`)
      element.setAttribute('download', filename)
      element.style.display = 'none'
      document.body.appendChild(element)
      element.click()
      document.body.removeChild(element)
    }
  })

  const templates = templatesData || []

  // reportsAPI is a frontend fixture (no real report backend) — never
  // present it as real business data outside development.
  if (!isDevSurface()) return <UnavailableSurface title="Relatórios" />

  return (
    <div className="space-y-6">
      <div>
        <h1 className="text-3xl font-bold text-text-primary">Relatórios</h1>
        <p className="text-text-secondary mt-1">Gere e exporte relatórios de desempenho</p>
      </div>

      {!generatedReport ? (
        <>
          <div>
            <h2 className="text-xl font-semibold text-text-primary mb-4">Templates Disponíveis</h2>
            <div className="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-4">
              {templates.map((template) => (
                <div
                  key={template.id}
                  onClick={() => setSelectedTemplate(template.id)}
                  className="p-6 bg-surface rounded-lg border border-border-subtle hover:border-accent-primary hover:shadow-lg cursor-pointer transition"
                >
                  <div className="text-4xl mb-4">{template.icon}</div>
                  <h3 className="text-lg font-semibold text-text-primary">{template.name}</h3>
                  <p className="text-sm text-text-secondary mt-2">{template.description}</p>
                  <button
                    onClick={(e) => {
                      e.stopPropagation()
                      generateMutation.mutate(template.id)
                    }}
                    disabled={generateMutation.isPending}
                    className="mt-4 w-full px-4 py-2 bg-accent-primary text-on-accent rounded-lg hover:bg-accent-primary-hover disabled:opacity-50"
                  >
                    {generateMutation.isPending ? 'Gerando...' : 'Gerar'}
                  </button>
                </div>
              ))}
            </div>
          </div>

          {/* Modal de Seleção */}
          {selectedTemplate && !generatedReport && (
            <div className="fixed inset-0 bg-black/50 flex items-center justify-center z-50">
              <div className="bg-surface rounded-lg p-6 max-w-md w-full mx-4">
                <h2 className="text-xl font-bold text-text-primary mb-4">Confirmar Geração</h2>
                <p className="text-text-secondary mb-6">
                  Você está prestes a gerar um relatório para {templates.find(t => t.id === selectedTemplate)?.name}.
                </p>
                <div className="flex gap-3 justify-end">
                  <button
                    onClick={() => setSelectedTemplate(null)}
                    className="px-4 py-2 border border-border-light rounded-lg text-text-primary hover:bg-surface-hover"
                  >
                    Cancelar
                  </button>
                  <button
                    onClick={() => generateMutation.mutate(selectedTemplate)}
                    disabled={generateMutation.isPending}
                    className="px-4 py-2 bg-accent-primary text-on-accent rounded-lg hover:bg-accent-primary-hover disabled:opacity-50"
                  >
                    {generateMutation.isPending ? 'Gerando...' : 'Gerar'}
                  </button>
                </div>
              </div>
            </div>
          )}
        </>
      ) : (
        <>
          {/* Relatório Gerado */}
          <div className="bg-surface rounded-lg border border-border-subtle shadow-sm p-8">
            <div className="flex items-center justify-between mb-6">
              <div>
                <h2 className="text-2xl font-bold text-text-primary">{generatedReport.data.title}</h2>
                <p className="text-text-secondary mt-1">Período: {generatedReport.data.period}</p>
              </div>
              <div className="text-right">
                <p className="text-sm text-text-secondary">Gerado em</p>
                <p className="text-sm font-semibold text-text-primary">
                  {new Date(generatedReport.generated_at).toLocaleDateString('pt-BR')}
                </p>
              </div>
            </div>

            <div className="grid grid-cols-2 md:grid-cols-4 gap-4 mb-8">
              {generatedReport.data.metrics.map((metric: any, idx: number) => (
                <div key={idx} className="p-4 bg-surface-muted rounded-lg">
                  <p className="text-sm text-text-secondary">{metric.label}</p>
                  <p className="text-2xl font-bold text-text-primary mt-1">{metric.value}</p>
                  <p className="text-xs text-status-success mt-1">{metric.trend}</p>
                </div>
              ))}
            </div>

            {/* Tabela de Resumo */}
            <div className="mb-8">
              <h3 className="text-lg font-semibold text-text-primary mb-4">Resumo</h3>
              <div className="grid grid-cols-2 md:grid-cols-5 gap-4">
                {Object.entries(generatedReport.data.summary).map(([key, value]: [string, any]) => (
                  <div key={key} className="p-4 bg-status-info-soft rounded-lg border border-status-info-border">
                    <p className="text-xs font-semibold text-text-secondary uppercase">
                      {key.replace(/_/g, ' ')}
                    </p>
                    <p className="text-xl font-bold text-text-primary mt-2">{String(value)}</p>
                  </div>
                ))}
              </div>
            </div>

            {/* Ações */}
            <div className="flex gap-3">
              <button
                onClick={() => {
                  setGeneratedReport(null)
                  setSelectedTemplate(null)
                }}
                className="px-4 py-2 border border-border-light rounded-lg text-text-primary hover:bg-surface-hover"
              >
                Novo Relatório
              </button>
              <button
                onClick={() => exportMutation.mutate('json')}
                disabled={exportMutation.isPending}
                className="px-4 py-2 bg-status-success text-white rounded-lg hover:bg-status-success-hover disabled:opacity-50"
              >
                {exportMutation.isPending ? 'Exportando...' : 'Exportar JSON'}
              </button>
              <button
                onClick={() => exportMutation.mutate('csv')}
                disabled={exportMutation.isPending}
                className="px-4 py-2 bg-status-success text-white rounded-lg hover:bg-status-success-hover disabled:opacity-50"
              >
                {exportMutation.isPending ? 'Exportando...' : 'Exportar CSV'}
              </button>
            </div>
          </div>
        </>
      )}
    </div>
  )
}
