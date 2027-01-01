// Fixed host script. No model strings or selectors are interpolated here.
(() => {
  const focus = document.activeElement
  const editable = !!focus && (focus.isContentEditable ||
    (focus.matches('textarea,input') && !focus.matches(':disabled') && !focus.readOnly &&
     ['textarea','text','search','email','url','tel','number'].includes(focus.type)))
  const elements = []
  const visible = el => el.checkVisibility({visibilityProperty:true, opacityProperty:true})
  const accessibleName = el => {
    const ids = el.getAttribute('aria-labelledby')?.trim().split(/\s+/).slice(0, 8) || []
    const labelled = ids.map(id => document.getElementById(id)?.textContent?.trim()).filter(Boolean).join(' ')
    return labelled || el.getAttribute('aria-label') || el.labels?.[0]?.innerText || el.placeholder ||
      el.title || (!el.isContentEditable && !el.matches('input,textarea') && el.innerText) ||
      (el.matches('input[type=button],input[type=submit],input[type=reset]') && el.value) || el.name || ''
  }
  for (const el of document.querySelectorAll('button,input,select,textarea,a[href],summary,[role=button],[role=link],[role=checkbox],[role=radio],[role=switch],[role=tab],[role=textbox],[role=menuitem],[role=combobox],[contenteditable]:not([contenteditable=false])')) {
    if (!visible(el)) continue
    const r = el.getBoundingClientRect()
    const x = Math.floor(r.left + r.width/2), y = Math.floor(r.top + r.height/2)
    if (!el.contains(document.elementFromPoint(x,y))) continue
    const role = el.getAttribute('role') || (el.matches('input') ? el.type : el.localName)
    const name = accessibleName(el)
    const checked = el.getAttribute('aria-checked')
    elements.push({role:role.slice(0,40), name:name.trim().slice(0,96), x, y,
      focused:el===focus, disabled:el.matches(':disabled,[aria-disabled=true]'),
      checked:el.matches('input[type=checkbox],input[type=radio]') ? el.checked :
        ['true', 'false'].includes(checked) ? checked === 'true' : undefined})
    if (elements.length === 60) break
  }
  const range = document.createRange()
  const nodes = document.createTreeWalker(document.body,NodeFilter.SHOW_TEXT)
  let text = '', count = 0
  while (nodes.nextNode() && text.length < 3000 && ++count <= 5000) {
    const node = nodes.currentNode
    if (!node.data.trim() || !visible(node.parentElement)) continue
    range.selectNodeContents(node)
    const r = range.getBoundingClientRect()
    if (r.width && r.height && r.right>0 && r.bottom>0 && r.left<innerWidth && r.top<innerHeight)
      text += node.data.trim().slice(0,512)+'\n'
  }
  return {text:text.trim(), elements, editable}
})()
