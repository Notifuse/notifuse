/**
 * Supported languages for workspace content translations.
 * Must match the list in internal/domain/languages.go.
 */
export const SUPPORTED_LANGUAGES: Record<string, string> = {
  ar: 'Arabic',
  ca: 'Catalan',
  cs: 'Czech',
  da: 'Danish',
  de: 'German',
  el: 'Greek',
  en: 'English',
  es: 'Spanish',
  fi: 'Finnish',
  fr: 'French',
  he: 'Hebrew',
  hi: 'Hindi',
  hu: 'Hungarian',
  id: 'Indonesian',
  it: 'Italian',
  ja: 'Japanese',
  ko: 'Korean',
  nl: 'Dutch',
  nb: 'Norwegian Bokmal',
  pl: 'Polish',
  pt: 'Portuguese',
  'pt-BR': 'Portuguese (Brazil)',
  ro: 'Romanian',
  ru: 'Russian',
  sk: 'Slovak',
  sv: 'Swedish',
  th: 'Thai',
  tr: 'Turkish',
  uk: 'Ukrainian',
  vi: 'Vietnamese',
  zh: 'Chinese',
  'zh-TW': 'Chinese (Traditional)'
}

/**
 * Detects the user's browser language and matches it against SUPPORTED_LANGUAGES.
 * Tries exact match first (handles pt-BR, zh-TW), then base code (fr-FR → fr),
 * falls back to 'en'.
 */
export function getBrowserLanguage(): string {
  const browserLang = navigator.language
  if (SUPPORTED_LANGUAGES[browserLang]) return browserLang
  const base = browserLang.split('-')[0]
  if (SUPPORTED_LANGUAGES[base]) return base
  return 'en'
}

/**
 * Language options for Ant Design Select (workspace supported languages).
 */
export const LANGUAGE_OPTIONS = Object.entries(SUPPORTED_LANGUAGES)
  .map(([code, name]) => ({
    label: `${name} (${code})`,
    value: code
  }))
  .sort((a, b) => a.label.localeCompare(b.label))

export type Language = {
  value: string
  label: string
  name: string
}

export const Languages = [
  {
    value: 'aa',
    label: 'aa - Afar',
    name: 'Afar'
  },
  {
    value: 'ab',
    label: 'ab - Abkhazian',
    name: 'Abkhazian'
  },
  {
    value: 'ae',
    label: 'ae - Avestan',
    name: 'Avestan'
  },
  {
    value: 'af',
    label: 'af - Afrikaans',
    name: 'Afrikaans'
  },
  {
    value: 'ak',
    label: 'ak - Akan',
    name: 'Akan'
  },
  {
    value: 'am',
    label: 'am - Amharic',
    name: 'Amharic'
  },
  {
    value: 'an',
    label: 'an - Aragonese',
    name: 'Aragonese'
  },
  {
    value: 'ar',
    label: 'ar - Arabic',
    name: 'Arabic'
  },
  {
    value: 'as',
    label: 'as - Assamese',
    name: 'Assamese'
  },
  {
    value: 'av',
    label: 'av - Avaric',
    name: 'Avaric'
  },
  {
    value: 'ay',
    label: 'ay - Aymara',
    name: 'Aymara'
  },
  {
    value: 'az',
    label: 'az - Azerbaijani',
    name: 'Azerbaijani'
  },
  {
    value: 'ba',
    label: 'ba - Bashkir',
    name: 'Bashkir'
  },
  {
    value: 'be',
    label: 'be - Belarusian',
    name: 'Belarusian'
  },
  {
    value: 'bg',
    label: 'bg - Bulgarian',
    name: 'Bulgarian'
  },
  {
    value: 'bh',
    label: 'bh - Bihari languages',
    name: 'Bihari languages'
  },
  {
    value: 'bi',
    label: 'bi - Bislama',
    name: 'Bislama'
  },
  {
    value: 'bm',
    label: 'bm - Bambara',
    name: 'Bambara'
  },
  {
    value: 'bn',
    label: 'bn - Bengali',
    name: 'Bengali'
  },
  {
    value: 'bo',
    label: 'bo - Tibetan',
    name: 'Tibetan'
  },
  {
    value: 'br',
    label: 'br - Breton',
    name: 'Breton'
  },
  {
    value: 'bs',
    label: 'bs - Bosnian',
    name: 'Bosnian'
  },
  {
    value: 'ca',
    label: 'ca - Catalan; Valencian',
    name: 'Catalan; Valencian'
  },
  {
    value: 'ce',
    label: 'ce - Chechen',
    name: 'Chechen'
  },
  {
    value: 'ch',
    label: 'ch - Chamorro',
    name: 'Chamorro'
  },
  {
    value: 'co',
    label: 'co - Corsican',
    name: 'Corsican'
  },
  {
    value: 'cr',
    label: 'cr - Cree',
    name: 'Cree'
  },
  {
    value: 'cs',
    label: 'cs - Czech',
    name: 'Czech'
  },
  {
    value: 'cu',
    label: 'cu - Church Slavic; Old Slavonic; Church Slavonic; Old Bulgarian; Old Church Slavonic',
    name: 'Church Slavic; Old Slavonic; Church Slavonic; Old Bulgarian; Old Church Slavonic'
  },
  {
    value: 'cv',
    label: 'cv - Chuvash',
    name: 'Chuvash'
  },
  {
    value: 'cy',
    label: 'cy - Welsh',
    name: 'Welsh'
  },
  {
    value: 'da',
    label: 'da - Danish',
    name: 'Danish'
  },
  {
    value: 'de',
    label: 'de - German',
    name: 'German'
  },
  {
    value: 'dv',
    label: 'dv - Divehi; Dhivehi; Maldivian',
    name: 'Divehi; Dhivehi; Maldivian'
  },
  {
    value: 'dz',
    label: 'dz - Dzongkha',
    name: 'Dzongkha'
  },
  {
    value: 'ee',
    label: 'ee - Ewe',
    name: 'Ewe'
  },
  {
    value: 'el',
    label: 'el - Greek, Modern (1453-)',
    name: 'Greek, Modern (1453-)'
  },
  {
    value: 'en',
    label: 'en - English',
    name: 'English'
  },
  {
    value: 'eo',
    label: 'eo - Esperanto',
    name: 'Esperanto'
  },
  {
    value: 'es',
    label: 'es - Spanish; Castilian',
    name: 'Spanish; Castilian'
  },
  {
    value: 'et',
    label: 'et - Estonian',
    name: 'Estonian'
  },
  {
    value: 'eu',
    label: 'eu - Basque',
    name: 'Basque'
  },
  {
    value: 'fa',
    label: 'fa - Persian',
    name: 'Persian'
  },
  {
    value: 'ff',
    label: 'ff - Fulah',
    name: 'Fulah'
  },
  {
    value: 'fi',
    label: 'fi - Finnish',
    name: 'Finnish'
  },
  {
    value: 'fj',
    label: 'fj - Fijian',
    name: 'Fijian'
  },
  {
    value: 'fo',
    label: 'fo - Faroese',
    name: 'Faroese'
  },
  {
    value: 'fr',
    label: 'fr - French',
    name: 'French'
  },
  {
    value: 'fy',
    label: 'fy - Western Frisian',
    name: 'Western Frisian'
  },
  {
    value: 'ga',
    label: 'ga - Irish',
    name: 'Irish'
  },
  {
    value: 'gd',
    label: 'gd - Gaelic; Scottish Gaelic',
    name: 'Gaelic; Scottish Gaelic'
  },
  {
    value: 'gl',
    label: 'gl - Galician',
    name: 'Galician'
  },
  {
    value: 'gn',
    label: 'gn - Guarani',
    name: 'Guarani'
  },
  {
    value: 'gu',
    label: 'gu - Gujarati',
    name: 'Gujarati'
  },
  {
    value: 'gv',
    label: 'gv - Manx',
    name: 'Manx'
  },
  {
    value: 'ha',
    label: 'ha - Hausa',
    name: 'Hausa'
  },
  {
    value: 'he',
    label: 'he - Hebrew',
    name: 'Hebrew'
  },
  {
    value: 'hi',
    label: 'hi - Hindi',
    name: 'Hindi'
  },
  {
    value: 'ho',
    label: 'ho - Hiri Motu',
    name: 'Hiri Motu'
  },
  {
    value: 'hr',
    label: 'hr - Croatian',
    name: 'Croatian'
  },
  {
    value: 'ht',
    label: 'ht - Haitian; Haitian Creole',
    name: 'Haitian; Haitian Creole'
  },
  {
    value: 'hu',
    label: 'hu - Hungarian',
    name: 'Hungarian'
  },
  {
    value: 'hy',
    label: 'hy - Armenian',
    name: 'Armenian'
  },
  {
    value: 'hz',
    label: 'hz - Herero',
    name: 'Herero'
  },
  {
    value: 'ia',
    label: 'ia - Interlingua (International Auxiliary Language Association)',
    name: 'Interlingua (International Auxiliary Language Association)'
  },
  {
    value: 'id',
    label: 'id - Indonesian',
    name: 'Indonesian'
  },
  {
    value: 'ie',
    label: 'ie - Interlingue; Occidental',
    name: 'Interlingue; Occidental'
  },
  {
    value: 'ig',
    label: 'ig - Igbo',
    name: 'Igbo'
  },
  {
    value: 'ii',
    label: 'ii - Sichuan Yi; Nuosu',
    name: 'Sichuan Yi; Nuosu'
  },
  {
    value: 'ik',
    label: 'ik - Inupiaq',
    name: 'Inupiaq'
  },
  {
    value: 'io',
    label: 'io - Ido',
    name: 'Ido'
  },
  {
    value: 'is',
    label: 'is - Icelandic',
    name: 'Icelandic'
  },
  {
    value: 'it',
    label: 'it - Italian',
    name: 'Italian'
  },
  {
    value: 'iu',
    label: 'iu - Inuktitut',
    name: 'Inuktitut'
  },
  {
    value: 'ja',
    label: 'ja - Japanese',
    name: 'Japanese'
  },
  {
    value: 'jv',
    label: 'jv - Javanese',
    name: 'Javanese'
  },
  {
    value: 'ka',
    label: 'ka - Georgian',
    name: 'Georgian'
  },
  {
    value: 'kg',
    label: 'kg - Kongo',
    name: 'Kongo'
  },
  {
    value: 'ki',
    label: 'ki - Kikuyu; Gikuyu',
    name: 'Kikuyu; Gikuyu'
  },
  {
    value: 'kj',
    label: 'kj - Kuanyama; Kwanyama',
    name: 'Kuanyama; Kwanyama'
  },
  {
    value: 'kk',
    label: 'kk - Kazakh',
    name: 'Kazakh'
  },
  {
    value: 'kl',
    label: 'kl - Kalaallisut; Greenlandic',
    name: 'Kalaallisut; Greenlandic'
  },
  {
    value: 'km',
    label: 'km - Central Khmer',
    name: 'Central Khmer'
  },
  {
    value: 'kn',
    label: 'kn - Kannada',
    name: 'Kannada'
  },
  {
    value: 'ko',
    label: 'ko - Korean',
    name: 'Korean'
  },
  {
    value: 'kr',
    label: 'kr - Kanuri',
    name: 'Kanuri'
  },
  {
    value: 'ks',
    label: 'ks - Kashmiri',
    name: 'Kashmiri'
  },
  {
    value: 'ku',
    label: 'ku - Kurdish',
    name: 'Kurdish'
  },
  {
    value: 'kv',
    label: 'kv - Komi',
    name: 'Komi'
  },
  {
    value: 'kw',
    label: 'kw - Cornish',
    name: 'Cornish'
  },
  {
    value: 'ky',
    label: 'ky - Kirghiz; Kyrgyz',
    name: 'Kirghiz; Kyrgyz'
  },
  {
    value: 'la',
    label: 'la - Latin',
    name: 'Latin'
  },
  {
    value: 'lb',
    label: 'lb - Luxembourgish; Letzeburgesch',
    name: 'Luxembourgish; Letzeburgesch'
  },
  {
    value: 'lg',
    label: 'lg - Ganda',
    name: 'Ganda'
  },
  {
    value: 'li',
    label: 'li - Limburgan; Limburger; Limburgish',
    name: 'Limburgan; Limburger; Limburgish'
  },
  {
    value: 'ln',
    label: 'ln - Lingala',
    name: 'Lingala'
  },
  {
    value: 'lo',
    label: 'lo - Lao',
    name: 'Lao'
  },
  {
    value: 'lt',
    label: 'lt - Lithuanian',
    name: 'Lithuanian'
  },
  {
    value: 'lu',
    label: 'lu - Luba-Katanga',
    name: 'Luba-Katanga'
  },
  {
    value: 'lv',
    label: 'lv - Latvian',
    name: 'Latvian'
  },
  {
    value: 'mg',
    label: 'mg - Malagasy',
    name: 'Malagasy'
  },
  {
    value: 'mh',
    label: 'mh - Marshallese',
    name: 'Marshallese'
  },
  {
    value: 'mi',
    label: 'mi - Maori',
    name: 'Maori'
  },
  {
    value: 'mk',
    label: 'mk - Macedonian',
    name: 'Macedonian'
  },
  {
    value: 'ml',
    label: 'ml - Malayalam',
    name: 'Malayalam'
  },
  {
    value: 'mn',
    label: 'mn - Mongolian',
    name: 'Mongolian'
  },
  {
    value: 'mr',
    label: 'mr - Marathi',
    name: 'Marathi'
  },
  {
    value: 'ms',
    label: 'ms - Malay',
    name: 'Malay'
  },
  {
    value: 'mt',
    label: 'mt - Maltese',
    name: 'Maltese'
  },
  {
    value: 'my',
    label: 'my - Burmese',
    name: 'Burmese'
  },
  {
    value: 'na',
    label: 'na - Nauru',
    name: 'Nauru'
  },
  {
    value: 'nb',
    label: 'nb - Bokmål, Norwegian; Norwegian Bokmål',
    name: 'Bokmål, Norwegian; Norwegian Bokmål'
  },
  {
    value: 'nd',
    label: 'nd - Ndebele, North; North Ndebele',
    name: 'Ndebele, North; North Ndebele'
  },
  {
    value: 'ne',
    label: 'ne - Nepali',
    name: 'Nepali'
  },
  {
    value: 'ng',
    label: 'ng - Ndonga',
    name: 'Ndonga'
  },
  {
    value: 'nl',
    label: 'nl - Dutch; Flemish',
    name: 'Dutch; Flemish'
  },
  {
    value: 'nn',
    label: 'nn - Norwegian Nynorsk; Nynorsk, Norwegian',
    name: 'Norwegian Nynorsk; Nynorsk, Norwegian'
  },
  {
    value: 'no',
    label: 'no - Norwegian',
    name: 'Norwegian'
  },
  {
    value: 'nr',
    label: 'nr - Ndebele, South; South Ndebele',
    name: 'Ndebele, South; South Ndebele'
  },
  {
    value: 'nv',
    label: 'nv - Navajo; Navaho',
    name: 'Navajo; Navaho'
  },
  {
    value: 'ny',
    label: 'ny - Chichewa; Chewa; Nyanja',
    name: 'Chichewa; Chewa; Nyanja'
  },
  {
    value: 'oc',
    label: 'oc - Occitan (post 1500); Provençal',
    name: 'Occitan (post 1500); Provençal'
  },
  {
    value: 'oj',
    label: 'oj - Ojibwa',
    name: 'Ojibwa'
  },
  {
    value: 'om',
    label: 'om - Oromo',
    name: 'Oromo'
  },
  {
    value: 'or',
    label: 'or - Oriya',
    name: 'Oriya'
  },
  {
    value: 'os',
    label: 'os - Ossetian; Ossetic',
    name: 'Ossetian; Ossetic'
  },
  {
    value: 'pa',
    label: 'pa - Panjabi; Punjabi',
    name: 'Panjabi; Punjabi'
  },
  {
    value: 'pi',
    label: 'pi - Pali',
    name: 'Pali'
  },
  {
    value: 'pl',
    label: 'pl - Polish',
    name: 'Polish'
  },
  {
    value: 'ps',
    label: 'ps - Pushto; Pashto',
    name: 'Pushto; Pashto'
  },
  {
    value: 'pt',
    label: 'pt - Portuguese',
    name: 'Portuguese'
  },
  {
    value: 'qu',
    label: 'qu - Quechua',
    name: 'Quechua'
  },
  {
    value: 'rm',
    label: 'rm - Romansh',
    name: 'Romansh'
  },
  {
    value: 'rn',
    label: 'rn - Rundi',
    name: 'Rundi'
  },
  {
    value: 'ro',
    label: 'ro - Romanian; Moldavian; Moldovan',
    name: 'Romanian; Moldavian; Moldovan'
  },
  {
    value: 'ru',
    label: 'ru - Russian',
    name: 'Russian'
  },
  {
    value: 'rw',
    label: 'rw - Kinyarwanda',
    name: 'Kinyarwanda'
  },
  {
    value: 'sa',
    label: 'sa - Sanskrit',
    name: 'Sanskrit'
  },
  {
    value: 'sc',
    label: 'sc - Sardinian',
    name: 'Sardinian'
  },
  {
    value: 'sd',
    label: 'sd - Sindhi',
    name: 'Sindhi'
  },
  {
    value: 'se',
    label: 'se - Northern Sami',
    name: 'Northern Sami'
  },
  {
    value: 'sg',
    label: 'sg - Sango',
    name: 'Sango'
  },
  {
    value: 'si',
    label: 'si - Sinhala; Sinhalese',
    name: 'Sinhala; Sinhalese'
  },
  {
    value: 'sk',
    label: 'sk - Slovak',
    name: 'Slovak'
  },
  {
    value: 'sl',
    label: 'sl - Slovenian',
    name: 'Slovenian'
  },
  {
    value: 'sm',
    label: 'sm - Samoan',
    name: 'Samoan'
  },
  {
    value: 'sn',
    label: 'sn - Shona',
    name: 'Shona'
  },
  {
    value: 'so',
    label: 'so - Somali',
    name: 'Somali'
  },
  {
    value: 'sq',
    label: 'sq - Albanian',
    name: 'Albanian'
  },
  {
    value: 'sr',
    label: 'sr - Serbian',
    name: 'Serbian'
  },
  {
    value: 'ss',
    label: 'ss - Swati',
    name: 'Swati'
  },
  {
    value: 'st',
    label: 'st - Sotho, Southern',
    name: 'Sotho, Southern'
  },
  {
    value: 'su',
    label: 'su - Sundanese',
    name: 'Sundanese'
  },
  {
    value: 'sv',
    label: 'sv - Swedish',
    name: 'Swedish'
  },
  {
    value: 'sw',
    label: 'sw - Swahili',
    name: 'Swahili'
  },
  {
    value: 'ta',
    label: 'ta - Tamil',
    name: 'Tamil'
  },
  {
    value: 'te',
    label: 'te - Telugu',
    name: 'Telugu'
  },
  {
    value: 'tg',
    label: 'tg - Tajik',
    name: 'Tajik'
  },
  {
    value: 'th',
    label: 'th - Thai',
    name: 'Thai'
  },
  {
    value: 'ti',
    label: 'ti - Tigrinya',
    name: 'Tigrinya'
  },
  {
    value: 'tk',
    label: 'tk - Turkmen',
    name: 'Turkmen'
  },
  {
    value: 'tl',
    label: 'tl - Tagalog',
    name: 'Tagalog'
  },
  {
    value: 'tn',
    label: 'tn - Tswana',
    name: 'Tswana'
  },
  {
    value: 'to',
    label: 'to - Tonga (Tonga Islands)',
    name: 'Tonga (Tonga Islands)'
  },
  {
    value: 'tr',
    label: 'tr - Turkish',
    name: 'Turkish'
  },
  {
    value: 'ts',
    label: 'ts - Tsonga',
    name: 'Tsonga'
  },
  {
    value: 'tt',
    label: 'tt - Tatar',
    name: 'Tatar'
  },
  {
    value: 'tw',
    label: 'tw - Twi',
    name: 'Twi'
  },
  {
    value: 'ty',
    label: 'ty - Tahitian',
    name: 'Tahitian'
  },
  {
    value: 'ug',
    label: 'ug - Uighur; Uyghur',
    name: 'Uighur; Uyghur'
  },
  {
    value: 'uk',
    label: 'uk - Ukrainian',
    name: 'Ukrainian'
  },
  {
    value: 'ur',
    label: 'ur - Urdu',
    name: 'Urdu'
  },
  {
    value: 'uz',
    label: 'uz - Uzbek',
    name: 'Uzbek'
  },
  {
    value: 've',
    label: 've - Venda',
    name: 'Venda'
  },
  {
    value: 'vi',
    label: 'vi - Vietnamese',
    name: 'Vietnamese'
  },
  {
    value: 'vo',
    label: 'vo - Volapük',
    name: 'Volapük'
  },
  {
    value: 'wa',
    label: 'wa - Walloon',
    name: 'Walloon'
  },
  {
    value: 'wo',
    label: 'wo - Wolof',
    name: 'Wolof'
  },
  {
    value: 'xh',
    label: 'xh - Xhosa',
    name: 'Xhosa'
  },
  {
    value: 'yi',
    label: 'yi - Yiddish',
    name: 'Yiddish'
  },
  {
    value: 'yo',
    label: 'yo - Yoruba',
    name: 'Yoruba'
  },
  {
    value: 'za',
    label: 'za - Zhuang; Chuang',
    name: 'Zhuang; Chuang'
  },
  {
    value: 'zh',
    label: 'zh - Chinese',
    name: 'Chinese'
  },
  {
    value: 'zu',
    label: 'zu - Zulu',
    name: 'Zulu'
  }
]
