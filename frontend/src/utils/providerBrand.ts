// providerBrand.ts shares brand presentation, search aliases and filter identity
// across the model catalog, group editor and marketplace. A group stores the label
// selected in the editor. Catalog filtering always uses the original service ID.

// Keep the Tailwind utilities literal so every tone is present in production CSS.
// check-ui-allow: third-party monochrome provider brand swatches use neutral palettes
const palettes = {
  orange: {
    badgeClass:
      'bg-orange-100 text-orange-900 ring-orange-200 dark:bg-orange-500/20 dark:text-orange-50 dark:ring-orange-400/30',
    iconWrapClass:
      'bg-orange-50 text-orange-700 ring-orange-200 dark:bg-orange-500/15 dark:text-orange-200 dark:ring-orange-400/30',
  },
  blue: {
    badgeClass:
      'bg-blue-100 text-blue-900 ring-blue-200 dark:bg-blue-500/20 dark:text-blue-50 dark:ring-blue-400/30',
    iconWrapClass:
      'bg-blue-50 text-blue-700 ring-blue-200 dark:bg-blue-500/15 dark:text-blue-200 dark:ring-blue-400/30',
  },
  sky: {
    badgeClass:
      'bg-sky-100 text-sky-900 ring-sky-200 dark:bg-sky-500/20 dark:text-sky-50 dark:ring-sky-400/30',
    iconWrapClass:
      'bg-sky-50 text-sky-700 ring-sky-200 dark:bg-sky-500/15 dark:text-sky-200 dark:ring-sky-400/30',
  },
  zinc: {
    badgeClass:
      'bg-zinc-100 text-zinc-900 ring-zinc-200 dark:bg-zinc-500/20 dark:text-zinc-50 dark:ring-zinc-400/30',
    iconWrapClass:
      'bg-zinc-50 text-zinc-800 ring-zinc-200 dark:bg-zinc-500/15 dark:text-zinc-200 dark:ring-zinc-400/30',
  },
  emerald: {
    badgeClass:
      'bg-emerald-100 text-emerald-900 ring-emerald-200 dark:bg-emerald-500/20 dark:text-emerald-50 dark:ring-emerald-400/30',
    iconWrapClass:
      'bg-emerald-50 text-emerald-700 ring-emerald-200 dark:bg-emerald-500/15 dark:text-emerald-200 dark:ring-emerald-400/30',
  },
  indigo: {
    badgeClass:
      'bg-indigo-100 text-indigo-900 ring-indigo-200 dark:bg-indigo-500/20 dark:text-indigo-50 dark:ring-indigo-400/30',
    iconWrapClass:
      'bg-indigo-50 text-indigo-700 ring-indigo-200 dark:bg-indigo-500/15 dark:text-indigo-200 dark:ring-indigo-400/30',
  },
  amber: {
    badgeClass:
      'bg-amber-100 text-amber-900 ring-amber-200 dark:bg-amber-500/20 dark:text-amber-50 dark:ring-amber-400/30',
    iconWrapClass:
      'bg-amber-50 text-amber-700 ring-amber-200 dark:bg-amber-500/15 dark:text-amber-200 dark:ring-amber-400/30',
  },
  neutral: {
    badgeClass:
      'bg-neutral-100 text-neutral-900 ring-neutral-200 dark:bg-neutral-500/20 dark:text-neutral-50 dark:ring-neutral-400/30',
    iconWrapClass:
      'bg-neutral-50 text-neutral-800 ring-neutral-200 dark:bg-neutral-500/15 dark:text-neutral-200 dark:ring-neutral-400/30',
  },
  gray: {
    badgeClass:
      'bg-gray-100 text-gray-900 ring-gray-200 dark:bg-gray-500/20 dark:text-gray-50 dark:ring-gray-400/30',
    iconWrapClass:
      'bg-gray-50 text-gray-800 ring-gray-200 dark:bg-gray-500/15 dark:text-gray-200 dark:ring-gray-400/30',
  },
  yellow: {
    badgeClass:
      'bg-yellow-100 text-yellow-900 ring-yellow-200 dark:bg-yellow-500/20 dark:text-yellow-50 dark:ring-yellow-400/30',
    iconWrapClass:
      'bg-yellow-50 text-yellow-700 ring-yellow-200 dark:bg-yellow-500/15 dark:text-yellow-200 dark:ring-yellow-400/30',
  },
  teal: {
    badgeClass:
      'bg-teal-100 text-teal-900 ring-teal-200 dark:bg-teal-500/20 dark:text-teal-50 dark:ring-teal-400/30',
    iconWrapClass:
      'bg-teal-50 text-teal-700 ring-teal-200 dark:bg-teal-500/15 dark:text-teal-200 dark:ring-teal-400/30',
  },
  cyan: {
    badgeClass:
      'bg-cyan-100 text-cyan-900 ring-cyan-200 dark:bg-cyan-500/20 dark:text-cyan-50 dark:ring-cyan-400/30',
    iconWrapClass:
      'bg-cyan-50 text-cyan-700 ring-cyan-200 dark:bg-cyan-500/15 dark:text-cyan-200 dark:ring-cyan-400/30',
  },
  violet: {
    badgeClass:
      'bg-violet-100 text-violet-900 ring-violet-200 dark:bg-violet-500/20 dark:text-violet-50 dark:ring-violet-400/30',
    iconWrapClass:
      'bg-violet-50 text-violet-700 ring-violet-200 dark:bg-violet-500/15 dark:text-violet-200 dark:ring-violet-400/30',
  },
  stone: {
    badgeClass:
      'bg-stone-100 text-stone-900 ring-stone-200 dark:bg-stone-500/20 dark:text-stone-50 dark:ring-stone-400/30',
    iconWrapClass:
      'bg-stone-50 text-stone-800 ring-stone-200 dark:bg-stone-500/15 dark:text-stone-200 dark:ring-stone-400/30',
  },
  rose: {
    badgeClass:
      'bg-rose-100 text-rose-900 ring-rose-200 dark:bg-rose-500/20 dark:text-rose-50 dark:ring-rose-400/30',
    iconWrapClass:
      'bg-rose-50 text-rose-700 ring-rose-200 dark:bg-rose-500/15 dark:text-rose-200 dark:ring-rose-400/30',
  },
  purple: {
    badgeClass:
      'bg-purple-100 text-purple-900 ring-purple-200 dark:bg-purple-500/20 dark:text-purple-50 dark:ring-purple-400/30',
    iconWrapClass:
      'bg-purple-50 text-purple-700 ring-purple-200 dark:bg-purple-500/15 dark:text-purple-200 dark:ring-purple-400/30',
  },
  slate: {
    badgeClass:
      'bg-slate-100 text-slate-900 ring-slate-200 dark:bg-slate-500/20 dark:text-slate-50 dark:ring-slate-400/30',
    iconWrapClass:
      'bg-slate-50 text-slate-800 ring-slate-200 dark:bg-slate-500/15 dark:text-slate-200 dark:ring-slate-400/30',
  },
  unknown: {
    badgeClass:
      'bg-slate-100 text-slate-800 ring-slate-200 dark:bg-slate-500/20 dark:text-slate-100 dark:ring-slate-400/30',
    iconWrapClass:
      'bg-slate-50 text-slate-600 ring-slate-200 dark:bg-slate-500/15 dark:text-slate-200 dark:ring-slate-400/30',
  },
  green: {
    badgeClass:
      'bg-green-100 text-green-900 ring-green-200 dark:bg-green-500/20 dark:text-green-50 dark:ring-green-400/30',
    iconWrapClass:
      'bg-green-50 text-green-700 ring-green-200 dark:bg-green-500/15 dark:text-green-200 dark:ring-green-400/30',
  },
  lime: {
    badgeClass:
      'bg-lime-100 text-lime-900 ring-lime-200 dark:bg-lime-500/20 dark:text-lime-50 dark:ring-lime-400/30',
    iconWrapClass:
      'bg-lime-50 text-lime-700 ring-lime-200 dark:bg-lime-500/15 dark:text-lime-200 dark:ring-lime-400/30',
  },
  red: {
    badgeClass:
      'bg-red-100 text-red-900 ring-red-200 dark:bg-red-500/20 dark:text-red-50 dark:ring-red-400/30',
    iconWrapClass:
      'bg-red-50 text-red-700 ring-red-200 dark:bg-red-500/15 dark:text-red-200 dark:ring-red-400/30',
  },
  pink: {
    badgeClass:
      'bg-pink-100 text-pink-900 ring-pink-200 dark:bg-pink-500/20 dark:text-pink-50 dark:ring-pink-400/30',
    iconWrapClass:
      'bg-pink-50 text-pink-700 ring-pink-200 dark:bg-pink-500/15 dark:text-pink-200 dark:ring-pink-400/30',
  },
  fuchsia: {
    badgeClass:
      'bg-fuchsia-100 text-fuchsia-900 ring-fuchsia-200 dark:bg-fuchsia-500/20 dark:text-fuchsia-50 dark:ring-fuchsia-400/30',
    iconWrapClass:
      'bg-fuchsia-50 text-fuchsia-700 ring-fuchsia-200 dark:bg-fuchsia-500/15 dark:text-fuchsia-200 dark:ring-fuchsia-400/30',
  },
}

// Each brand contributes one group choice. Aliases match both the raw catalog
// spelling and the user-facing name without adding duplicate choices.
function brand<Key extends string>(
  key: Key,
  label: string,
  tone: keyof typeof palettes,
  aliases: string[] = [],
  iconKey: string | null = key,
) {
  const { badgeClass, iconWrapClass } = palettes[tone]
  return { key, label, iconKey, aliases, badgeClass, iconWrapClass }
}

const unknown = brand('unknown', '未知供应商', 'unknown', ['未知'], null)

// Established model families can also appear inside names without separators.
// Order determines which brand wins when multiple fragments occur together.
const modelFamilies = [
  brand('anthropic', 'Anthropic', 'orange', ['claude']),
  brand('deepseek', 'DeepSeek', 'blue', ['deep seek']),
  brand('google', 'Google', 'sky', [
    'gemini',
    'gemma',
    'vertex',
    'google ai studio',
    'imagen',
    'veo',
    'nano-banana',
  ]),
  brand('moonshot', 'Moonshot', 'zinc', ['kimi', 'moonshotai']),
  brand('openai', 'OpenAI', 'emerald', ['open ai', 'chatgpt', 'gpt', 'dalle', 'sora']),
  brand('zhipu', '智谱', 'indigo', ['zai', 'z.ai', 'zhipuai', 'glm', 'chatglm', 'cogview']),
  brand('alibaba', '阿里巴巴', 'amber', [
    '阿里',
    'aliyun',
    '通义',
    '通义千问',
    'tongyi',
    'qwen',
    'qwq',
    'wanx',
  ]),
  brand('xai', 'xAI', 'neutral', ['x.ai', 'grok']),
  brand('midjourney', 'Midjourney', 'gray', ['mj']),
  brand('mistral', 'Mistral', 'yellow', [
    'mixtral',
    'codestral',
    'pixtral',
    'voxtral',
    'magistral',
  ]),
  brand('meta', 'Meta', 'blue', ['llama', 'llamaindex']),
  brand('cohere', 'Cohere', 'teal', ['command', 'c4ai']),
  brand('perplexity', 'Perplexity', 'cyan', ['pplx']),
  brand('openrouter', 'OpenRouter', 'violet', ['open router']),
  brand('ollama', 'Ollama', 'stone'),
  brand(
    'baidu',
    '百度千帆',
    'sky',
    ['百度', '千帆', 'qianfan', 'wenxin', '文心', 'ernie'],
    'wenxin',
  ),
  brand('iflytek', '讯飞星火', 'blue', ['讯飞', 'spark'], 'spark'),
  brand('tencent', '腾讯混元', 'indigo', ['腾讯', 'hunyuan', '混元'], 'hunyuan'),
  brand('ai360', '360', 'cyan'),
  brand('zeroone', '零一万物', 'emerald', ['01', '01ai', 'yi'], 'yi'),
  brand('doubao', '豆包', 'blue', [
    '字节',
    'bytedance',
    'volcengine',
    '火山引擎',
    'seedream',
    'seedance',
  ]),
  brand('xiaomi', '小米', 'orange', ['mi', 'mimo', 'mi mo', 'xiaomimimo'], 'xiaomimimo'),
  brand('minimax', 'MiniMax', 'rose', ['abab']),
  brand('suno', 'Suno', 'zinc'),
  brand('dify', 'Dify', 'blue'),
  brand('coze', 'Coze', 'purple', ['扣子']),
  brand('cloudflare', 'Cloudflare', 'orange', ['workers ai', '@cf']),
  brand('jina', 'Jina', 'slate'),
  brand('opencode', 'OpenCode', 'zinc', ['opencode zen', 'opencode go', 'opencode console']),
  brand('typesafe', 'TypeSafe', 'zinc', ['typesafe ai', 'jev']),
]

// Require a whole name or token for Latin service names. For example, Nova
// must not claim the middle of a custom group named "Innovation".
// @project-doc docs/interfaces/model_catalog_and_marketplace.md#marketplace_visibility
const brands = [
  ...modelFamilies,
  brand('abacus', 'Abacus.AI', 'blue', ['abacusai']),
  brand('abliteration-ai', 'Abliteration.ai', 'stone', ['abliteration']),
  brand('agnes', 'Agnes AI', 'violet'),
  brand('ai21', 'AI21 Labs', 'rose'),
  brand('amazon-bedrock', 'Amazon Bedrock', 'violet', ['bedrock', 'aws', 'aws bedrock']),
  brand('antigravity', 'Antigravity', 'rose', ['google antigravity']),
  brand('arcee', 'Arcee AI', 'teal'),
  brand('azure', 'Azure', 'sky', ['microsoft azure']),
  brand('baichuan', 'Baichuan', 'orange', ['百川', '百川智能']),
  brand('bailing', 'Bailing', 'blue', ['蚂蚁百灵', '百灵', 'ant ling']),
  brand('baseten', 'Baseten', 'purple'),
  brand('black-forest-labs', 'Black Forest Labs', 'zinc', ['bfl', 'flux']),
  brand('butler', 'Butler', 'indigo', ['butler compute']),
  brand('byteplus', 'BytePlus', 'sky', ['modelark']),
  brand('cerebras', 'Cerebras', 'orange'),
  brand('clarifai', 'Clarifai', 'blue'),
  brand('deepinfra', 'DeepInfra', 'blue'),
  brand('elevenlabs', 'ElevenLabs', 'neutral', ['eleven labs']),
  brand('fal', 'fal.ai', 'rose'),
  brand('fireworks-ai', 'Fireworks AI', 'violet', ['fireworks']),
  brand('github-copilot', 'GitHub Copilot', 'zinc', ['copilot']),
  brand('gnani', 'Gnani AI', 'orange'),
  brand('groq', 'Groq', 'orange'),
  brand('huggingface', 'Hugging Face', 'amber', ['hf']),
  brand('inception', 'Inception', 'indigo', ['inception labs']),
  brand('kling', 'Kling AI', 'green', ['可灵', '可灵AI']),
  brand('liquid', 'Liquid AI', 'sky'),
  brand('longcat', 'LongCat', 'green', ['美团', 'meituan']),
  brand('lucidquery', 'LucidQuery', 'cyan'),
  brand('meragpt', 'meraGPT', 'purple'),
  brand('microsoft', 'Microsoft', 'sky', ['微软']),
  brand('modelscope', 'ModelScope', 'violet', ['魔搭']),
  brand('morph', 'Morph', 'lime', ['morphllm']),
  brand('nova', 'Amazon Nova', 'fuchsia'),
  brand('nvidia', 'NVIDIA', 'lime', ['英伟达', 'nemotron']),
  brand('pioneer', 'Pioneer', 'orange', ['fastino']),
  brand('poolside', 'Poolside', 'indigo'),
  brand('qoder', 'Qoder', 'green'),
  brand('reflection', 'Reflection AI', 'green'),
  brand('replicate', 'Replicate', 'neutral'),
  brand('runway', 'Runway', 'neutral'),
  brand('sakana', 'Sakana AI', 'red'),
  brand('sarvam', 'Sarvam AI', 'orange'),
  brand('sensenova', 'SenseNova', 'purple', ['商汤', '商汤日日新', 'sensetime']),
  brand('siliconflow', 'SiliconFlow', 'violet', ['硅基流动', 'siliconcloud']),
  brand('stability', 'Stability AI', 'purple', ['stable diffusion']),
  brand('stepfun', 'StepFun', 'blue', ['阶跃星辰', 'stepfun-ai']),
  brand('thinkingmachines', 'Thinking Machines', 'red', ['tinker']),
  brand('together', 'Together AI', 'pink'),
  brand('turion', 'Turion', 'sky'),
  brand('unbiased', 'Unbiased', 'teal'),
  brand('upstage', 'Upstage', 'violet'),
  brand('vispark', 'Vispark', 'amber'),
  brand('vivgrid', 'Vivgrid', 'cyan'),
  brand('watsonx', 'IBM watsonx', 'blue', ['ibm', 'watsonx.ai']),
  brand('xpersona', 'Xpersona', 'indigo'),
  unknown,
]

export type ProviderBrand = (typeof brands)[number]
export type ProviderBrandKey = ProviderBrand['key']

// Group names and identifiers use the same separator-insensitive spelling.
// Dots and other punctuation stay significant for custom filter identities.
export function normalizeProviderBrand(value: string): string {
  return value
    .trim()
    .toLowerCase()
    .replace(/[\s_-]+/g, '')
}

const byAlias = new Map<string, ProviderBrand>()
for (const entry of brands) {
  for (const name of [entry.key, entry.label, ...entry.aliases]) {
    byAlias.set(normalizeProviderBrand(name), entry)
  }
}

// Short Latin aliases such as "mi" and "yi" only match whole tokens.
const embeddedBrands = new Set<ProviderBrand>([...modelFamilies, unknown])
const embeddedAliases = [...byAlias].filter(
  ([alias, entry]) =>
    /[\u4e00-\u9fff]/.test(alias) ||
    alias === '@cf' ||
    (embeddedBrands.has(entry) && alias.length >= 4),
)

// A selected label is persisted verbatim, including custom choices. Search
// terms let the user find a localized label by a service ID or family name.
export const defaultProviderBrandOptions = brands.map(({ key, label, aliases }) => ({
  value: label,
  label,
  search_terms: [key, ...aliases],
}))

// Whole-name lookup wins before ordered tokens and then embedded family names.
// This keeps Vispark distinct from Spark and Ollama distinct from Llama.
function findBrand(value: string): ProviderBrand | undefined {
  const normalized = normalizeProviderBrand(value)
  if (!normalized) return
  const exact = byAlias.get(normalized)
  if (exact) return exact

  for (const token of value.split(/[\s_/|,;:()[\]{}-]+/)) {
    const match = byAlias.get(normalizeProviderBrand(token))
    if (match) return match
  }
  return embeddedAliases.find(([alias]) => normalized.includes(alias))?.[1]
}

export function resolveProviderBrandKey(value?: string | null): ProviderBrandKey | null {
  return findBrand(value ?? '')?.key ?? null
}

export function resolveProviderBrand(value?: string | null): ProviderBrand {
  return findBrand(value ?? '') ?? unknown
}

export function providerBrandDisplayName(value?: string | null): string {
  const source = value?.trim()
  return source ? (findBrand(source)?.label ?? source) : unknown.label
}

// Display names for services must keep region and plan variants distinct.
export function providerServiceLabel(id: string): string {
  const entry = byAlias.get(normalizeProviderBrand(id))
  return entry?.key === id ? entry.label : id
}

// Searching for a brand finds its plans and regions without changing the
// exact service identifier submitted by each catalog filter.
export function providerServiceSearchTerms(id: string): string[] {
  const entry = findBrand(id)
  return entry ? [id, entry.label, ...entry.aliases] : [id]
}

// A custom name cannot collide with a recognized brand's filter identity.
export function providerBrandFilterKey(value?: string | null): string {
  const source = value?.trim()
  if (!source) return 'brand:unknown'
  const entry = findBrand(source)
  return entry ? `brand:${entry.key}` : `custom:${normalizeProviderBrand(source)}`
}
