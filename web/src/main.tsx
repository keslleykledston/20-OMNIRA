import ReactDOM from 'react-dom/client'
import App from './App'
import { ACTING_KEY, ACTING_NAME_KEY, installActingInterceptor } from './lib/acting'
import { authHeaders, hasSession, TENANT_KEY } from './lib/session'
import { installAppearance } from './lib/appearance'
import { installWriteTracker, pinTabContext, probeWorkspaceOperations } from './lib/workspaceContext'
import './index.css'

installAppearance()
installActingInterceptor()
// the operation (tenant + acting hub) belongs to this tab from now on, whatever other tabs choose
pinTabContext([TENANT_KEY, ACTING_KEY, ACTING_NAME_KEY])
installWriteTracker()
if (hasSession()) void probeWorkspaceOperations(authHeaders())

ReactDOM.createRoot(document.getElementById('root')!).render(
  <App />
)
