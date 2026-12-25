export function pickFileBlob(accept) {
  return new Promise(resolve => {
    const input = document.createElement('input')
    input.type = 'file'
    input.accept = Array.isArray(accept) ? accept.join(',') : accept
    input.hidden = true
    const finish = () => {
      const file = input.files[0]
      input.remove()
      resolve(file ? { status: 'file', file } : { status: 'cancel' })
    }
    input.addEventListener('change', finish, { once: true })
    input.addEventListener('cancel', finish, { once: true })
    document.body.append(input)
    input.click()
  })
}

export async function copyPath(path) {
  try {
    if (navigator.clipboard) {
      await navigator.clipboard.writeText(path)
      return true
    }
  } catch {}
  const active = document.activeElement
  const input = document.createElement('textarea')
  input.value = path
  input.readOnly = true
  input.style.cssText = 'position: fixed; inset: 0 auto auto 0; opacity: 0; pointer-events: none'
  document.body.append(input)
  try {
    input.select()
    return document.execCommand('copy')
  } catch {
    return false
  } finally {
    input.remove()
    active?.focus({ preventScroll: true })
  }
}
