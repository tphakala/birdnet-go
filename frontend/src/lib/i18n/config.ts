/**
 * Centralized i18n configuration
 * This is the single source of truth for all locale information
 */

export const LOCALES = {
  cs: { name: 'Čeština' },
  da: { name: 'Dansk' },
  en: { name: 'English' },
  de: { name: 'Deutsch' },
  es: { name: 'Espanol' },
  fi: { name: 'Suomi' },
  fr: { name: 'Francais' },
  hu: { name: 'Magyar' },
  it: { name: 'Italiano' },
  ko: { name: '한국어' },
  lv: { name: 'Latviešu' },
  nb: { name: 'Norsk bokmål' },
  nl: { name: 'Nederlands' },
  pl: { name: 'Polski' },
  pt: { name: 'Portugues' },
  sk: { name: 'Slovenčina' },
  sv: { name: 'Svenska' },
} as const;

export type Locale = keyof typeof LOCALES;
export const DEFAULT_LOCALE: Locale = 'en';
export const LOCALE_CODES = Object.keys(LOCALES) as Locale[];

/**
 * Check if a string is a valid locale code
 */
export function isValidLocale(locale: string): locale is Locale {
  return LOCALE_CODES.includes(locale as Locale);
}

/**
 * Get locale info by code
 */
export function getLocaleInfo(locale: Locale) {
  // Safe access since locale is typed as Locale
  // eslint-disable-next-line security/detect-object-injection
  return LOCALES[locale];
}

/**
 * Get non-default locales (used for routing)
 */
export const NON_DEFAULT_LOCALES = LOCALE_CODES.filter(code => code !== DEFAULT_LOCALE);
