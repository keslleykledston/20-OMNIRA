import { useAppearance } from '../lib/appearance'
import k3gLogo from '../assets/brand/k3g-logo.svg'
import k3gLogoWhite from '../assets/brand/k3g-logo-white.svg'
import k3gSymbol from '../assets/brand/k3g-symbol.svg'
import k3gSymbolWhite from '../assets/brand/k3g-symbol-white.svg'

// A marca da identidade escolhida (lib/appearance.ts). OMNIRA: círculo com balão de conversa e quatro nós, servido de /omnira.svg (public/),
// o mesmo usado como favicon. K3G: o logotipo do manual, colorido no claro e branco sólido no escuro; `compact` = só o símbolo.
// `size` é a altura. `label` vazio = decorativa (o nome já aparece em texto ao lado); com texto, vira a descrição acessível da imagem.
export function BrandMark({ size = 32, label = '', className = '', compact = false }: { size?: number; label?: string; className?: string; compact?: boolean }) {
  const { brand, theme } = useAppearance()
  const k3g = brand === 'k3g'
  const dark = theme === 'dark'
  const src = !k3g ? '/omnira.svg' : compact ? (dark ? k3gSymbolWhite : k3gSymbol) : dark ? k3gLogoWhite : k3gLogo
  const alt = k3g ? 'K3G Solutions' : label
  return (
    <img
      src={src}
      width={Math.round(size * (!k3g ? 1 : compact ? 0.72 : 2.207))}
      height={size}
      alt={alt}
      aria-hidden={alt === '' ? true : undefined}
      draggable={false}
      className={`flex-shrink-0 select-none ${className}`.trim()}
    />
  )
}
