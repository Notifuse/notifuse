import { describe, it, expect } from 'vitest'
import type { CompanyCondition, TreeNode } from './segment'

describe('company condition of a segment tree', () => {
  it('serialises a complete company leaf with the keys the server reads, and nothing else', () => {
    const tree: TreeNode = {
      kind: 'leaf',
      leaf: {
        source: 'companies',
        company: {
          operator: 'in',
          scope: 'primary',
          role_operator: 'contains',
          role_value: 'purchasing',
          filters: [{ field_name: 'industry', field_type: 'string', operator: 'equals', string_values: ['Health'] }]
        }
      }
    }
    const sent = JSON.parse(JSON.stringify(tree))
    expect(Object.keys(sent.leaf)).toEqual(['source', 'company'])
    expect(Object.keys(sent.leaf.company).sort()).toEqual(['filters', 'operator', 'role_operator', 'role_value', 'scope'])
  })

  it('accepts a company condition without filters or role', () => {
    const condition: CompanyCondition = { operator: 'not_in', scope: 'any' }
    expect(JSON.parse(JSON.stringify(condition))).toEqual({ operator: 'not_in', scope: 'any' })
  })
})
