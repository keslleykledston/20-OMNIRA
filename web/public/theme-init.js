// Aplica a aparência escolhida antes do primeiro desenho da página, para o escuro não piscar em branco. Mesma regra de src/lib/appearance.ts
// (o teste appearance.test.tsx roda os dois e compara). Sem dependências: roda antes do bundle.
(function () {
  var mode = null
  var brand = null
  try {
    mode = localStorage.getItem('omnira.appearance.mode')
    brand = localStorage.getItem('omnira.appearance.brand')
  } catch (e) {
    /* armazenamento bloqueado: fica o padrão */
  }
  var systemDark = !!window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches
  var theme = mode === 'dark' || (mode === 'auto' && systemDark) ? 'dark' : 'light'
  brand = brand === 'k3g' ? 'k3g' : 'omnira'
  var root = document.documentElement
  root.setAttribute('data-theme', theme)
  root.setAttribute('data-brand', brand)
  var meta = document.querySelector('meta[name="theme-color"]')
  if (meta) meta.setAttribute('content', brand === 'k3g' ? '#051830' : theme === 'dark' ? '#15252A' : '#0a6a93')
})()
