import { describe, test, expect } from 'vitest'
import { render, screen, fireEvent } from '@testing-library/react'
import InfoTip from './InfoTip'

function montar() {
  return render(
    <div>
      <p>fora do balão</p>
      <InfoTip label="Como a conta é feita">
        <p>regra completa</p>
      </InfoTip>
    </div>,
  )
}

const botao = () => screen.getByRole('button', { name: 'Como a conta é feita' })
const balao = () => screen.queryByRole('dialog', { name: 'Como a conta é feita' })

describe('InfoTip', () => {
  test('fechado: só o (i), sem o texto da regra', () => {
    montar()
    expect(botao().getAttribute('aria-expanded')).toBe('false')
    expect(balao()).toBeNull()
    expect(screen.queryByText('regra completa')).toBeNull()
  })

  test('clicar abre o balão com o conteúdo, num portal fora do card', () => {
    const { container } = montar()
    fireEvent.click(botao())
    const b = balao()
    expect(b).not.toBeNull()
    expect(b.textContent).toBe('regra completa')
    expect(botao().getAttribute('aria-expanded')).toBe('true')
    expect(botao().getAttribute('aria-controls')).toBe(b.id)
    expect(container.contains(b)).toBe(false) // card com overflow: hidden não corta
    expect(document.body.contains(b)).toBe(true)
  })

  test('clicar no (i) de novo fecha', () => {
    montar()
    fireEvent.click(botao())
    fireEvent.click(botao())
    expect(balao()).toBeNull()
    expect(botao().getAttribute('aria-expanded')).toBe('false')
  })

  test('Esc fecha e devolve o foco ao (i)', () => {
    montar()
    fireEvent.click(botao())
    fireEvent.keyDown(document, { key: 'Escape' })
    expect(balao()).toBeNull()
    expect(document.activeElement).toBe(botao())
  })

  test('clique fora fecha; clique dentro do balão não', () => {
    montar()
    fireEvent.click(botao())
    fireEvent.mouseDown(screen.getByText('regra completa'))
    expect(balao()).not.toBeNull()
    fireEvent.mouseDown(screen.getByText('fora do balão'))
    expect(balao()).toBeNull()
  })
})
