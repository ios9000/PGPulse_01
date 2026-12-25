import { describe, expect, it } from 'vitest'
import { escapeHtml } from './formatters'

describe('escapeHtml', () => {
  it('escapes markup characters', () => {
    expect(escapeHtml(`<img src=x onerror="alert('1')">&`)).toBe(
      '&lt;img src=x onerror=&quot;alert(&#39;1&#39;)&quot;&gt;&amp;',
    )
  })

  it('leaves plain text unchanged', () => {
    expect(escapeHtml('pg.connections.total 42%')).toBe('pg.connections.total 42%')
  })

  it('turns null, undefined and numbers into strings', () => {
    expect(escapeHtml(null)).toBe('')
    expect(escapeHtml(undefined)).toBe('')
    expect(escapeHtml(12.5)).toBe('12.5')
  })
})
