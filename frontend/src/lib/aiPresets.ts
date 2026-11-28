export const AI_PRESETS = [
  {
    id: 'claude',
    label: 'Claude',
    sub: 'api.anthropic.com',
    endpoint: 'https://api.anthropic.com/v1',
    model: 'claude-sonnet-5-5',
    models: ['claude-sonnet-5-5', 'claude-opus-5-5', 'claude-fable-5-2', 'claude-haiku-5-5'],
  },
  {
    id: 'chatgpt',
    label: 'ChatGPT',
    sub: 'api.openai.com',
    endpoint: 'https://api.openai.com/v1',
    model: 'gpt-6.2-sol',
    models: ['gpt-6.2-sol', 'gpt-6.2-astra', 'gpt-6.1-terra', 'gpt-6-luna'],
  },
  {
    id: 'gemini',
    label: 'Gemini',
    sub: 'generativelanguage.googleapis.com',
    endpoint: 'https://generativelanguage.googleapis.com/v1beta/openai',
    model: 'gemini-4-neon',
    models: ['gemini-4-neon', 'gemini-4-carbon', 'gemini-4-hydrogen', 'gemini-4-argon', 'gemini-3.5-flash-lite'],
  },
  {
    id: 'deepseek',
    label: 'DeepSeek',
    sub: 'api.deepseek.com',
    endpoint: 'https://api.deepseek.com/v1',
    model: 'deepseek-flash',
    models: ['deepseek-flash', 'deepseek-v4-pro', 'deepseek-chat', 'deepseek-reasoner'],
  },
];

export const AI_CLI_PRESETS = [
  {
    id: 'claude',
    label: 'Claude Code',
    command: 'claude',
    modelHint: '留空使用默认，如 sonnet / opus',
    models: ['sonnet', 'opus', 'haiku'],
  },
  {
    id: 'codex',
    label: 'Codex CLI',
    command: 'codex',
    modelHint: '留空使用默认，如 gpt-6.2-sol',
    models: ['gpt-6.2-sol', 'gpt-6.2-astra', 'gpt-6.1-terra', 'gpt-6.1-sol'],
  },
  {
    id: 'agy',
    label: 'Antigravity CLI',
    command: 'agy',
    modelHint: '留空使用默认，如 gemini-4-neon-high',
    models: ['gemini-4-neon-high', 'gemini-4-neon-medium', 'claude-sonnet-5-5-high', 'claude-opus-5-5-high'],
  },
  {
    id: 'custom',
    label: '自定义 CLI',
    command: '',
    modelHint: '可选模型参数',
    models: [] as string[],
  },
];
