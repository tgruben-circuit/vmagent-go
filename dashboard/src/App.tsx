import { BrowserRouter, Routes, Route } from 'react-router-dom'
import { Layout } from './components/Layout'
import Tasks from './pages/Tasks'
import Hosts from './pages/Hosts'
import Migrations from './pages/Migrations'
import Agents from './pages/Agents'

function Placeholder({ title }: { title: string }) {
  return <h2 className="text-2xl font-bold text-white">{title}</h2>
}

export default function App() {
  return (
    <BrowserRouter>
      <Routes>
        <Route element={<Layout />}>
          <Route index element={<Placeholder title="Overview" />} />
          <Route path="hosts" element={<Hosts />} />
          <Route path="agents" element={<Agents />} />
          <Route path="tasks" element={<Tasks />} />
          <Route path="migrations" element={<Migrations />} />
        </Route>
      </Routes>
    </BrowserRouter>
  )
}
