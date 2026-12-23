import ReactDOM from 'react-dom/client'
import AdminApp from './AdminApp'
import { installActingInterceptor } from '../lib/acting'
import { installAppearance } from '../lib/appearance'
import '../index.css'

installAppearance()
installActingInterceptor()

ReactDOM.createRoot(document.getElementById('root')!).render(<AdminApp />)
