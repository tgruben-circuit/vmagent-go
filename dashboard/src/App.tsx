import { BrowserRouter, Routes, Route } from 'react-router-dom'
import { Layout } from './components/Layout'

function Placeholder({ title }: { title: string }) {
  return <h2 className="text-2xl font-bold text-white">{title}</h2>
}

export default function App() {
  return (
    <BrowserRouter>
      <Routes>
        <Route element={<Layout />}>
          <Route index element={<Placeholder title="Overview" />} />
          <Route path="hosts" element={<Placeholder title="Hosts" />} />
          <Route path="agents" element={<Placeholder title="Agents" />} />
          <Route path="tasks" element={<Placeholder title="Tasks" />} />
          <Route path="migrations" element={<Placeholder title="Migrations" />} />
        </Route>
      </Routes>
    </BrowserRouter>
  )
}
