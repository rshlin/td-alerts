import type { Interval, Operator, RuleInput } from './types';

export const OPERATORS: [Operator, string][] = [
  ['crosses_above', 'crosses above'],
  ['crosses_below', 'crosses below'],
  ['gt', 'is above'],
  ['gte', 'is at or above'],
  ['lt', 'is below'],
  ['lte', 'is at or below'],
];

export const INTERVALS: [Interval, string][] = [
  ['1min', '1 min'],
  ['5min', '5 min'],
  ['1h', '1 hour'],
  ['1day', '1 day'],
];

export interface IndicatorSpec {
  title: string;
  params: Record<string, number>;
  lines?: [string, string][];
}

// The six the engine computes itself; they work on every interval.
export const INDICATORS: Record<string, IndicatorSpec> = {
  rsi: { title: 'RSI', params: { time_period: 14 } },
  sma: { title: 'SMA', params: { time_period: 20 } },
  ema: { title: 'EMA', params: { time_period: 20 } },
  macd: {
    title: 'MACD',
    params: { fast_period: 12, slow_period: 26, signal_period: 9 },
    lines: [
      ['macd', 'MACD line'],
      ['macd_signal', 'Signal line'],
      ['macd_hist', 'Histogram'],
    ],
  },
  bbands: {
    title: 'Bollinger Bands',
    params: { time_period: 20, sd: 2 },
    lines: [
      ['upper_band', 'Upper band'],
      ['middle_band', 'Middle band'],
      ['lower_band', 'Lower band'],
    ],
  },
  roc: { title: 'ROC', params: { time_period: 9 } },
};

// An agent may name an indicator anything, `constructor` too.
export const indicatorSpec = (name: string) =>
  Object.hasOwn(INDICATORS, name) ? INDICATORS[name] : undefined;

export const PARAM_TEXT: Record<string, string> = {
  time_period: 'Period',
  fast_period: 'Fast',
  slow_period: 'Slow',
  signal_period: 'Signal',
  sd: 'Deviations',
};

export const FIELDS: [string, string][] = [
  ['statistics.valuations_metrics.trailing_pe', 'P/E, trailing'],
  ['statistics.valuations_metrics.forward_pe', 'P/E, forward'],
  ['statistics.valuations_metrics.peg_ratio', 'PEG ratio'],
  ['statistics.valuations_metrics.price_to_book_mrq', 'Price to book'],
  ['statistics.valuations_metrics.market_capitalization', 'Market cap'],
  ['earnings.earnings.0.surprise_prc', 'Latest earnings surprise (%)'],
  ['earnings.earnings.0.eps_actual', 'Latest EPS'],
  ['income_statement.income_statement.0.sales', 'Sales, latest report'],
];

export interface Instrument {
  symbol: string;
  name: string;
  type: string;
}

const instrument = ([symbol, name, type]: [string, string, string]): Instrument => ({
  symbol,
  name,
  type,
});

const LISTED: [string, string, string][] = [
  ['EUR/USD', 'Euro / US Dollar', 'Forex'],
  ['GBP/USD', 'British Pound / US Dollar', 'Forex'],
  ['USD/JPY', 'US Dollar / Japanese Yen', 'Forex'],
  ['USD/CHF', 'US Dollar / Swiss Franc', 'Forex'],
  ['AUD/USD', 'Australian Dollar / US Dollar', 'Forex'],
  ['XAU/USD', 'Gold Spot / US Dollar', 'Commodity'],
  ['BTC/USD', 'Bitcoin / US Dollar', 'Crypto'],
  ['ETH/USD', 'Ethereum / US Dollar', 'Crypto'],
  ['SOL/USD', 'Solana / US Dollar', 'Crypto'],
  ['AAPL', 'Apple Inc', 'Stock'],
  ['MSFT', 'Microsoft Corp', 'Stock'],
  ['NVDA', 'NVIDIA Corp', 'Stock'],
  ['TSLA', 'Tesla Inc', 'Stock'],
  ['AMZN', 'Amazon.com Inc', 'Stock'],
  ['GOOGL', 'Alphabet Inc', 'Stock'],
  ['META', 'Meta Platforms Inc', 'Stock'],
  ['AMD', 'Advanced Micro Devices', 'Stock'],
  ['SPY', 'SPDR S&P 500 ETF', 'ETF'],
  ['QQQ', 'Invesco QQQ Trust', 'ETF'],
];

export const SYMBOLS = LISTED.map(instrument);

export const EXAMPLES: { title: string; rule: RuleInput }[] = [
  {
    title: 'EUR/USD breakout with low RSI',
    rule: {
      name: 'EUR/USD breakout with low RSI',
      symbols: ['EUR/USD'],
      condition: {
        all: [
          { left: { price: {} }, op: 'crosses_above', right: { value: 1.085 } },
          {
            left: { indicator: { name: 'rsi', interval: '5min', time_period: 14 } },
            op: 'lt',
            right: { value: 40 },
          },
        ],
      },
    },
  },
  {
    title: 'AAPL oversold on the daily chart',
    rule: {
      name: 'AAPL oversold',
      symbols: ['AAPL'],
      condition: {
        left: { indicator: { name: 'rsi', interval: '1day', time_period: 14 } },
        op: 'lt',
        right: { value: 30 },
      },
    },
  },
];

export const isListed = (symbol: string) =>
  symbol.startsWith('EVAL:') || SYMBOLS.some((known) => known.symbol === symbol);

const unslashed = (symbol: string) => symbol.replace('/', '');

export function suggestSymbols(query: string, taken: string[]): Instrument[] {
  const q = query.trim().toLowerCase();
  const matches = ({ symbol, name }: Instrument) =>
    [symbol, unslashed(symbol), name].some((text) => text.toLowerCase().includes(q));
  return SYMBOLS.filter((known) => !taken.includes(known.symbol) && matches(known)).slice(0, 6);
}

/** The listed symbol behind a typed `BITCOIN` or `EURUSD`, if there is one. */
export const meantSymbol = (typed: string, taken: string[]): string | undefined =>
  SYMBOLS.find(
    ({ symbol, name }) =>
      !taken.includes(symbol) &&
      (name.split(' ')[0]?.toUpperCase() === typed || unslashed(symbol) === typed),
  )?.symbol;
