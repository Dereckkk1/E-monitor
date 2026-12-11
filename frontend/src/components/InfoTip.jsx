import { useEffect, useId, useLayoutEffect, useRef, useState } from 'react'
import { createPortal } from 'react-dom'
import './InfoTip.css'

const GAP = 8
const MARGIN = 8

/**
 * Botão (i) que abre um balão de explicação ao clicar (mouse, toque ou
 * teclado). Fecha com Esc, com clique fora ou clicando no (i) de novo.
 *
 * O balão vai num portal no <body> com position: fixed porque os cards que
 * usam o (i) têm overflow: hidden — dentro deles o balão seria cortado.
 * Abre abaixo do botão; se não couber, abre acima.
 */
export default function InfoTip({ label, children, width = 340 }) {
  const [open, setOpen] = useState(false)
  const [anchor, setAnchor] = useState(null)
  const [pos, setPos] = useState(null)
  const btnRef = useRef(null)
  const popRef = useRef(null)
  const id = useId()

  function measure() {
    if (btnRef.current) setAnchor(btnRef.current.getBoundingClientRect())
  }

  function toggle(e) {
    e.stopPropagation()
    if (!open) {
      setPos(null) // remede ao reabrir: o card pode ter mudado de lugar
      measure()
    }
    setOpen((v) => !v)
  }

  useEffect(() => {
    if (!open) return
    function onDown(e) {
      if (popRef.current?.contains(e.target) || btnRef.current?.contains(e.target)) return
      setOpen(false)
    }
    function onKey(e) {
      if (e.key !== 'Escape') return
      setOpen(false)
      btnRef.current?.focus()
    }
    document.addEventListener('mousedown', onDown)
    document.addEventListener('keydown', onKey)
    window.addEventListener('resize', measure)
    window.addEventListener('scroll', measure, true)
    return () => {
      document.removeEventListener('mousedown', onDown)
      document.removeEventListener('keydown', onKey)
      window.removeEventListener('resize', measure)
      window.removeEventListener('scroll', measure, true)
    }
  }, [open])

  // Posição medida depois de montar: precisa da altura real do balão pra
  // decidir entre abrir abaixo ou acima do botão.
  useLayoutEffect(() => {
    if (!open || !anchor || !popRef.current) return
    const vw = window.innerWidth
    const vh = window.innerHeight
    const w = Math.min(width, vw - 2 * MARGIN)
    const h = popRef.current.offsetHeight
    const left = Math.min(Math.max(MARGIN, anchor.left + anchor.width / 2 - w / 2), vw - w - MARGIN)
    const below = vh - anchor.bottom - GAP - MARGIN
    const above = anchor.top - GAP - MARGIN
    if (h <= below || below >= above) {
      setPos({ left, width: w, top: anchor.bottom + GAP, maxHeight: Math.max(below, 120) })
    } else {
      setPos({ left, width: w, top: Math.max(MARGIN, anchor.top - GAP - Math.min(h, above)), maxHeight: above })
    }
  }, [open, anchor, width])

  return (
    <>
      <button
        ref={btnRef}
        type="button"
        className={'info-tip-btn' + (open ? ' info-tip-btn--open' : '')}
        aria-label={label}
        aria-expanded={open}
        aria-controls={open ? id : undefined}
        onClick={toggle}
      >
        <svg width="14" height="14" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" strokeLinecap="round" aria-hidden="true">
          <circle cx="8" cy="8" r="6.25" />
          <path d="M8 7.25v4" />
          <circle cx="8" cy="4.9" r=".4" fill="currentColor" />
        </svg>
      </button>
      {open && anchor && createPortal(
        <div
          ref={popRef}
          id={id}
          role="dialog"
          aria-label={label}
          className="info-tip-pop"
          style={pos ?? { left: -9999, top: 0, width: Math.min(width, window.innerWidth - 2 * MARGIN), visibility: 'hidden' }}
        >
          {children}
        </div>,
        document.body,
      )}
    </>
  )
}
