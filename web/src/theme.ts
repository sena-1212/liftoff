import { defineTheme } from '@astryxdesign/core/theme';
import { neutralTheme } from '@astryxdesign/theme-neutral';

// 바탕과 경계선은 무채색이다. 파랑은 주 버튼, 현재 메뉴, 진행 중인 단계에만 쓴다.
const FONT =
  '"Pretendard Variable", Pretendard, "Apple SD Gothic Neo", "Malgun Gothic", system-ui, sans-serif';

export const liftoffTheme = defineTheme({
  name: 'liftoff',
  extends: neutralTheme,
  typography: {
    body: { family: 'Pretendard Variable', fallbacks: FONT },
    heading: { family: 'Pretendard Variable', fallbacks: FONT },
    scale: { base: 14, ratio: 1.2 },
  },
  components: {
    // <dialog>는 바깥의 줄바꿈 설정을 물려받지 않아, 한국어가 낱말 중간에서 끊긴다.
    dialog: {
      base: {
        '--astryx-dialog-padding': 'var(--spacing-6)',
        wordBreak: 'keep-all',
        overflowWrap: 'anywhere',
      },
    },
    'alert-dialog-title': { base: { fontSize: '16px', fontWeight: '600', lineHeight: '24px' } },
    'alert-dialog-description': { base: { display: 'block', marginTop: 'var(--spacing-1)' } },
    'banner-description': { base: { fontSize: '13px', lineHeight: '20px' } },
    'dropdown-menu-section-heading': {
      base: { color: 'var(--color-text-primary)', fontSize: '14px', fontWeight: '600' },
    },
    button: {
      'variant:destructive': {
        backgroundColor: 'var(--color-error)',
        color: 'var(--color-on-error)',
      },
      'variant:secondary': {
        backgroundColor: 'var(--color-background-surface)',
        border: '1px solid var(--color-border-emphasized)',
      },
    },
  },
  tokens: {
    '--color-background-body': ['#ffffff', '#0e0f11'],
    '--color-background-surface': ['#ffffff', '#0e0f11'],
    '--color-background-card': ['#ffffff', '#0e0f11'],
    '--color-background-popover': ['#ffffff', '#1a1c1f'],
    '--color-background-muted': ['#fafafa', '#141518'],

    '--color-text-primary': ['#18181b', '#ededef'],
    '--color-text-secondary': ['#5f6068', '#a3a5ad'],
    '--color-text-accent': ['#1d5bc7', '#8ab4f8'],
    '--color-icon-accent': ['#1d5bc7', '#8ab4f8'],

    '--color-accent': ['#1d5bc7', '#8ab4f8'],
    '--color-accent-muted': ['#e8effb', '#1b2a44'],
    '--color-on-accent': ['#ffffff', '#0b1a33'],
    '--focus-outline-color': ['#1d5bc7', '#8ab4f8'],

    '--color-border': ['#e6e6e9', '#282a2f'],
    '--color-border-emphasized': ['#d0d1d6', '#3d4047'],

    '--color-background-gray': ['#f0f0f2', '#282a2f'],
    '--color-text-gray': ['#4a4b52', '#c3c5cb'],
    '--color-background-green': ['#e3f5e8', '#16301f'],
    '--color-text-green': ['#17663a', '#86d9a3'],
    '--color-background-yellow': ['#fdf1cf', '#372b0d'],
    '--color-text-yellow': ['#7a5200', '#f0c75e'],
    '--color-error-muted': ['#fdeceb', '#3a1a1c'],
    '--color-on-error-muted': ['#8f1d25', '#ffc2bc'],

    '--radius-inner': '4px',
    '--radius-element': '6px',
    '--radius-container': '8px',

    '--size-element-sm': '32px',
    '--size-element-md': '36px',
    '--size-element-lg': '40px',
  },
});
