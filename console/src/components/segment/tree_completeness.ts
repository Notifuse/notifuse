import {
  CompanyCondition,
  ContactListCondition,
  ContactTimelineCondition,
  CustomEventsGoalCondition,
  DimensionFilter,
  TreeNode,
  TreeNodeLeaf
} from '../../services/api/segment'
import { CompaniesTableSchema } from './table_schemas'
import { OPERATORS_BY_FIELD_TYPE } from './filterOperators'

// Mirrors the server-side rules that decide whether a tree compiles into SQL: TreeNode.Validate
// in internal/domain/tree.go, plus the exact value counts the query builder requires for date
// operators. A condition open in the form goes through every intermediate state as the user
// fills it in, so the drawer asks this before auto-previewing rather than letting the backend
// reject half-filled conditions.

const FIELD_TYPES = ['string', 'number', 'time', 'json']
const JSON_FIELD_NAMES = [
  'custom_json_1',
  'custom_json_2',
  'custom_json_3',
  'custom_json_4',
  'custom_json_5'
]
const VALUELESS_OPERATORS = ['is_set', 'is_not_set']
const COUNT_OPERATORS = ['at_least', 'at_most', 'exactly']
const CONTACT_LIST_OPERATORS = ['in', 'not_in']
const GOAL_TYPES = ['*', 'purchase', 'subscription', 'lead', 'signup', 'booking', 'trial', 'other']
const AGGREGATE_OPERATORS = ['sum', 'count', 'avg', 'min', 'max']
const GOAL_COMPARISON_OPERATORS = ['gte', 'lte', 'eq', 'between']

const isFilled = (value: string | undefined | null): boolean => !!value && value.length > 0

/** Whether a dimension/property filter carries everything the query builder needs. */
export const isFilterComplete = (filter: DimensionFilter | null | undefined): boolean => {
  if (!filter) return false
  if (!filter.field_name || !filter.operator) return false
  if (!FIELD_TYPES.includes(filter.field_type)) return false

  if (filter.json_path?.length) {
    if (!JSON_FIELD_NAMES.includes(filter.field_name)) return false
    if (filter.json_path.some((segment) => !isFilled(segment))) return false
  }

  if (filter.field_type === 'json') {
    if (!JSON_FIELD_NAMES.includes(filter.field_name)) return false
    // A json filter reads a value out of the document, so it needs a path to read — except
    // for existence checks, which apply to the column itself.
    if (!filter.json_path?.length && !VALUELESS_OPERATORS.includes(filter.operator)) return false
  }

  if (VALUELESS_OPERATORS.includes(filter.operator)) return true

  const stringValues = filter.string_values ?? []
  const numberValues = filter.number_values ?? []

  switch (filter.operator) {
    case 'in_array':
      return stringValues.length > 0
    case 'in_date_range':
    case 'not_in_date_range':
      // BETWEEN needs both bounds, and a range picker reports a single side mid-selection.
      return stringValues.length === 2 && stringValues.every(isFilled)
    case 'in_the_last_days':
    case 'not_in_the_last_days':
      return stringValues.length === 1 && isFilled(stringValues[0])
    default:
      break
  }

  // A cleared number input reports null, which the server would read as 0.
  if (filter.field_type === 'number')
    return numberValues.length > 0 && numberValues.every((value) => typeof value === 'number' && Number.isFinite(value))
  // An empty string cast to a timestamp is a Postgres error, not an empty match.
  if (filter.field_type === 'time') return stringValues.length > 0 && stringValues.every(isFilled)
  return stringValues.length > 0
}

/**
 * Whether a filter row of the editor may be confirmed. Stricter than isFilterComplete, which also
 * decides what an automation keeps and what the preview sends, and so has to accept every filter
 * the server compiles — including the ones built through the API. The editor asks for what its own
 * forms always asked for: a path to read a value out of a JSON column, and no blank value.
 */
export const isFilterRowComplete = (
  filter: DimensionFilter | null | undefined,
  isJsonField: boolean
): boolean => {
  if (!isFilterComplete(filter) || !filter) return false
  if (VALUELESS_OPERATORS.includes(filter.operator)) return true
  if (isJsonField && !filter.json_path?.length) return false
  if (filter.field_type !== 'number' && (filter.string_values ?? []).some((value) => !isFilled(value?.trim())))
    return false
  return true
}

const areFiltersComplete = (filters: DimensionFilter[] | undefined): boolean =>
  (filters ?? []).every(isFilterComplete)

/** Whether a timeframe carries the exact number of dates its operator consumes. */
const isTimeframeComplete = (
  operator: string | undefined,
  values: string[] | undefined
): boolean => {
  const timeframeValues = values ?? []

  switch (operator ?? 'anytime') {
    case 'anytime':
      return true
    case 'in_date_range':
      return timeframeValues.length === 2 && timeframeValues.every(isFilled)
    case 'before_date':
    case 'after_date':
    case 'in_the_last_days':
      return timeframeValues.length === 1 && isFilled(timeframeValues[0])
    default:
      return false
  }
}

// The white space Go's strings.TrimSpace removes (unicode.IsSpace). JavaScript's trim differs: it
// keeps U+0085 and removes U+FEFF, so a value it calls blank the server may not, and the other way.
const GO_SPACE = '\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000'
const GO_TRIM = new RegExp(`^[${GO_SPACE}]+|[${GO_SPACE}]+$`, 'g')

/** A string trimmed as the server trims it (Go's strings.TrimSpace). */
export const trimLikeServer = (value: string): string => value.replace(GO_TRIM, '')

const COMPANY_CONDITION_OPERATORS = ['in', 'not_in']
const COMPANY_CONDITION_SCOPES = ['any', 'primary']
/** domain.MaxCompanyConditionFilters */
export const MAX_COMPANY_CONDITION_FILTERS = 20
/** domain.MaxContactCompanyRoleLength, counted in characters (runes) as the server counts it. */
export const MAX_COMPANY_ROLE_LENGTH = 100

/** Whether a company filter is one the server compiles (validateCompanyFilter, company_condition.go). */
const isCompanyFilterComplete = (filter: DimensionFilter | null | undefined): boolean => {
  if (!filter || !isFilterComplete(filter)) return false
  const field = CompaniesTableSchema.fields[filter.field_name]
  if (!field) return false
  // A JSON column is read as any type, with any operator: the query builder checks it.
  if (field.type === 'json') return true
  if (filter.field_type !== field.type) return false
  const operators = OPERATORS_BY_FIELD_TYPE[field.type as 'string' | 'number' | 'time'] as string[] | undefined
  if (!operators?.includes(filter.operator)) return false
  if (filter.field_name === 'domain' && !VALUELESS_OPERATORS.includes(filter.operator)) {
    const values = (filter.string_values ?? []).map((value) => trimLikeServer(value ?? ''))
    if (values.some((value) => value === '')) return false
    // A domain has at least two labels: an exact domain without a dot (IDNA's ideographic and
    // full-width dots included) is still being typed. Only a check looser than the server's,
    // which judges the rest of the syntax at save.
    if (filter.operator === 'equals' || filter.operator === 'not_equals') {
      return values.every((value) => /[.\u3002\uFF0E\uFF61]/.test(value))
    }
  }
  return true
}

/**
 * Whether a filter row of the company editor is finished: complete like any row, and an exact
 * domain has its dot. The editor shows a row that is not as unfinished.
 */
export const isCompanyFilterRowComplete = (filter: DimensionFilter, isJsonField: boolean): boolean => {
  if (!isFilterRowComplete(filter, isJsonField)) return false
  if (filter.field_name !== 'domain' || (filter.operator !== 'equals' && filter.operator !== 'not_equals')) return true
  return (filter.string_values ?? []).every((value) => /[.\u3002\uFF0E\uFF61]/.test(value ?? ''))
}

/** Whether a company condition is one the server accepts (CompanyCondition.Validate). */
export const isCompanyConditionComplete = (condition: CompanyCondition | undefined): boolean => {
  if (!condition) return false
  if (!COMPANY_CONDITION_OPERATORS.includes(condition.operator)) return false
  if (!COMPANY_CONDITION_SCOPES.includes(condition.scope)) return false
  const roleOperator = condition.role_operator || 'any'
  const role = condition.role_value ?? ''
  const hasRole = trimLikeServer(role) !== ''
  switch (roleOperator) {
    case 'contains':
    case 'equals':
      if (!hasRole || [...role].length > MAX_COMPANY_ROLE_LENGTH) return false
      break
    case 'any':
    case 'is_not_set':
      if (hasRole) return false
      break
    default:
      return false
  }
  const filters = condition.filters ?? []
  if (filters.length > MAX_COMPANY_CONDITION_FILTERS) return false
  return filters.every(isCompanyFilterComplete)
}

const isContactListComplete = (condition: ContactListCondition | undefined): boolean => {
  if (!condition) return false
  if (!CONTACT_LIST_OPERATORS.includes(condition.operator)) return false
  return isFilled(condition.list_id)
}

const isContactTimelineComplete = (condition: ContactTimelineCondition | undefined): boolean => {
  if (!condition) return false
  if (!isFilled(condition.kind)) return false
  if (!COUNT_OPERATORS.includes(condition.count_operator)) return false
  if (typeof condition.count_value !== 'number' || condition.count_value < 0) return false
  if (!isTimeframeComplete(condition.timeframe_operator, condition.timeframe_values)) return false
  return areFiltersComplete(condition.filters)
}

const isCustomEventsGoalComplete = (condition: CustomEventsGoalCondition | undefined): boolean => {
  if (!condition) return false
  if (!GOAL_TYPES.includes(condition.goal_type)) return false
  if (!AGGREGATE_OPERATORS.includes(condition.aggregate_operator)) return false
  if (!GOAL_COMPARISON_OPERATORS.includes(condition.operator)) return false
  if (typeof condition.value !== 'number') return false
  if (condition.operator === 'between' && typeof condition.value_2 !== 'number') return false
  if (!isTimeframeComplete(condition.timeframe_operator, condition.timeframe_values)) return false
  return areFiltersComplete(condition.filters)
}

export const isLeafComplete = (leaf: TreeNodeLeaf | undefined): boolean => {
  if (!leaf) return false

  switch (leaf.source) {
    case 'contacts':
      return (leaf.contact?.filters?.length ?? 0) > 0 && areFiltersComplete(leaf.contact?.filters)
    case 'contact_lists':
      return isContactListComplete(leaf.contact_list)
    case 'contact_timeline':
      return isContactTimelineComplete(leaf.contact_timeline)
    case 'custom_events_goals':
      return isCustomEventsGoalComplete(leaf.custom_events_goal)
    case 'companies':
      return isCompanyConditionComplete(leaf.company)
    case 'retention':
      return (
        leaf.retention?.operator === 'expires_within_days' &&
        Number.isInteger(leaf.retention.days) &&
        leaf.retention.days >= 1 &&
        leaf.retention.days <= 365
      )
    default:
      return false
  }
}

/**
 * Whether a tree can be sent to segments.preview without the backend rejecting it. Used to hold
 * back the auto-preview while a condition is half-filled, so the last known count stays on screen
 * instead of being replaced by an error.
 */
export const isTreeQueryable = (node: TreeNode | null | undefined): boolean => {
  if (!node) return false

  if (node.kind === 'branch') {
    if (!node.branch) return false
    if (node.branch.operator !== 'and' && node.branch.operator !== 'or') return false
    if (!node.branch.leaves?.length) return false
    return node.branch.leaves.every(isTreeQueryable)
  }

  if (node.kind === 'leaf') return isLeafComplete(node.leaf)

  return false
}

// Reports whether a tree carries any leaf at all. An editor hands back a branch with zero
// leaves for "nothing configured", which is not the same thing as no conditions: the server
// rejects an empty branch outright (TreeNodeBranch.Validate in internal/domain/tree.go).
export const HasLeaf = (node: TreeNode | null | undefined): boolean => {
  if (!node) return false
  if (node.kind === 'leaf') return Boolean(node.leaf)

  return (node.branch?.leaves ?? []).some((child: TreeNode) => HasLeaf(child))
}

// Reports whether any leaf in the tree reads from the given source, so a caller can show the
// guidance that applies to one source without guessing from the shape of the form.
export const treeUsesSource = (node: TreeNode | null | undefined, source: string): boolean => {
  if (!node) return false
  if (node.kind === 'leaf') return node.leaf?.source === source

  return (node.branch?.leaves ?? []).some((child: TreeNode) => treeUsesSource(child, source))
}

/**
 * Drops everything the server would reject, returning undefined when nothing survives.
 *
 * The tree editor commits a leaf the moment a source is picked, before any filter exists — so
 * a user who opens the editor, picks "Contact property" and then changes their mind leaves a
 * leaf behind that TreeNodeBranch.Validate refuses ("contact condition must have at least one
 * filter"). Left in place it blocks every later save of the automation, including edits made
 * since, and the panel meanwhile counts it as a configured condition.
 *
 * Identity is preserved when nothing is dropped, so a caller can tell a real change from a
 * no-op and avoid writing to its config for nothing.
 */
export const pruneIncompleteConditions = (node: TreeNode | null | undefined): TreeNode | undefined => {
  if (!node) return undefined

  if (node.kind === 'leaf') {
    return isLeafComplete(node.leaf) ? node : undefined
  }

  if (node.kind !== 'branch' || !node.branch) return undefined

  const original = node.branch.leaves ?? []
  const leaves = original
    .map(pruneIncompleteConditions)
    .filter((leaf): leaf is TreeNode => Boolean(leaf))

  if (!leaves.length) return undefined

  const unchanged =
    leaves.length === original.length && leaves.every((leaf, index) => leaf === original[index])

  return unchanged ? node : { ...node, branch: { ...node.branch, leaves } }
}

/**
 * The tree as the editor can open it. The editor draws a group at the root, and the console always
 * saves one, but the API accepts a single condition there: such a tree opened on « A branch
 * condition is required... » and could not be edited. It is wrapped in an « all » group, which
 * matches the same contacts.
 */
export const asEditableRoot = (tree: TreeNode | null | undefined): TreeNode | undefined => {
  if (!tree) return undefined
  if (tree.kind === 'leaf') return { kind: 'branch', branch: { operator: 'and', leaves: [tree] } }
  return tree
}

