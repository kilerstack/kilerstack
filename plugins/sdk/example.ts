// A small ui function with the SDK: a counter kept in the page state, a form with a field error and a toast.
import { answer, button, field, form, handler, page, stat, toast } from './ui.ts'

interface State { count: number }

handler<State>(({ action, values, state }) => {
  const st: State = { count: state?.count ?? 0 }
  const draw = () => [page('Example', [
    stat('Count', st.count),
    button('Add one', 'inc', { tone: 'primary' }),
    form('rename', 'rename', [field.text('name', 'Name', { required: true })], { submit: 'Rename' }),
  ])]
  if (action === 'inc') st.count++
  if (action === 'rename') {
    const name = String(values.name ?? '').trim()
    if (name.length < 3) return answer(draw(), { errors: { name: 'Use at least 3 characters.' }, state: st })
    return answer(draw(), { toast: toast(`Renamed to ${name}`), state: st })
  }
  return answer(draw(), { state: st })
})
