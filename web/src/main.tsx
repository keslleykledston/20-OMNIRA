import ReactDOM from 'react-dom/client'
import App from './App'
import { ACTING_KEY, ACTING_NAME_KEY, installActingInterceptor } from './lib/acting'
import { hasSession, TENANT_KEY } from './lib/session'
import { pinTabContext, probeWorkspaceOperations } from './lib/workspaceContext'
import './index.css'

installActingInterceptor()
// the operation (tenant + acting hub) belongs to this tab from now on, whatever other tabs choose
pinTabContext([TENANT_KEY, ACTING_KEY, ACTING_NAME_KEY])
if (hasSession()) void probeWorkspaceOperations()

ReactDOM.createRoot(document.getElementById('root')!).render(
  <App />
)
