import type { components } from '../api/schema';

type Schemas = components['schemas'];

export type Rule = Schemas['Rule'];
export type RuleInput = Schemas['RuleInput'];
export type Condition = Schemas['Condition'];
export type Comparison = Schemas['Comparison'];
export type NewsCondition = Schemas['NewsCondition'];
export type Operand = Schemas['Operand'];
export type Indicator = Schemas['Indicator'];
export type Operator = Schemas['Operator'];
export type Interval = Schemas['Interval'];
export type Alert = Schemas['Alert'];
export type BacktestAlert = Schemas['BacktestAlert'];
