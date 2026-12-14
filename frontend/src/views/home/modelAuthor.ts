// modelAuthor.ts assigns developer bylines to marketplace models on the homepage.
// Public marketplace groups can serve models from multiple developers under
// native or custom relay aliases. Server-resolved canonical author identifiers
// take precedence when present, falling back to verified model-family prefixes.

// CATALOG_AUTHOR_NAMES maps canonical backend catalog author IDs to homepage display labels.
const CATALOG_AUTHOR_NAMES: Record<string, string> = {
  openai: 'OpenAI',
  anthropic: 'Anthropic',
  google: 'Google',
  deepseek: 'DeepSeek',
  xai: 'xAI',
  zhipuai: 'Z.AI',
  zai: 'Z.AI',
  moonshotai: 'Moonshot AI',
  minimax: 'MiniMax',
  alibaba: 'Alibaba',
  typesafe: 'TypeSafe AI',
  'bytedance-seed': 'ByteDance',
  tencent: 'Tencent',
  mistral: 'Mistral AI',
  meta: 'Meta',
  stepfun: 'StepFun',
  xiaomi: 'Xiaomi',
  nvidia: 'NVIDIA',
  cohere: 'Cohere',
  perplexity: 'Perplexity',
  inclusionai: 'Ant Group',
  meituan: 'Meituan',
  amazon: 'Amazon',
  microsoft: 'Microsoft',
}

// MODEL_AUTHORS maps verified model families to the developer names used when no
// canonical catalog author accompanies the marketplace record.
const MODEL_AUTHORS = [
  { family: /^(?:gpt|chatgpt|codex|dall-e|sora|whisper|o[134])(?:[-_.]|$)/, name: 'OpenAI' },
  { family: /^claude(?:[-_.]|$)/, name: 'Anthropic' },
  { family: /^(?:gemini|gemma|imagen|veo|nano-banana)(?:[-_.]|$)/, name: 'Google' },
  { family: /^deepseek(?:[-_.]|$)/, name: 'DeepSeek' },
  { family: /^grok(?:[-_.]|$)/, name: 'xAI' },
  { family: /^(?:glm|chatglm)(?:\d|[-_.]|$)/, name: 'Z.AI' },
  { family: /^(?:kimi|moonshot)(?:[-_.]|$)/, name: 'Moonshot AI' },
  { family: /^(?:minimax|abab)(?:\d|[-_.]|$)/, name: 'MiniMax' },
  { family: /^(?:qwen|qwq|qvq)(?:\d|[-_.]|$)/, name: 'Alibaba' },
  { family: /^jev(?:[-_.]|$)/, name: 'TypeSafe AI' },
]

// modelAuthor resolves the developer byline for a marketplace model. A verified
// catalogAuthor identifier from route resolution wins over name patterns so
// custom relay aliases with reference_model still display their author; absent
// or unknown author IDs fall back to final-segment family matching.
export function modelAuthor(modelId: string, catalogAuthor?: string | null): string | null {
  const normalizedAuthor = (catalogAuthor || '').trim().toLowerCase()
  if (normalizedAuthor && CATALOG_AUTHOR_NAMES[normalizedAuthor]) {
    return CATALOG_AUTHOR_NAMES[normalizedAuthor]
  }
  const familyId = modelId
    .slice(modelId.lastIndexOf('/') + 1)
    .trim()
    .toLowerCase()
  return MODEL_AUTHORS.find(({ family }) => family.test(familyId))?.name ?? null
}
