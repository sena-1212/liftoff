import { defineTheme } from '@astryxdesign/core/theme';
import { neutralTheme } from '@astryxdesign/theme-neutral';

// 바탕과 경계선은 무채색에 가깝다. 라이트에서는 아주 옅은 푸른 회색이다. 파랑은 연결선, 진행 단계, 초점 표시와 소개 화면의 시작 버튼에만 쓴다.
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
    // 확인창과 알림은 바깥의 줄바꿈 설정을 물려받지 않아, 한국어가 낱말 중간에서 끊긴다.
    dialog: {
      base: {
        '--astryx-dialog-padding': 'var(--spacing-6)',
        wordBreak: 'keep-all',
        overflowWrap: 'anywhere',
      },
    },
    toast: { base: { wordBreak: 'keep-all' } },
    'alert-dialog-title': { base: { fontSize: '16px', fontWeight: '600', lineHeight: '24px' } },
    'alert-dialog-description': { base: { display: 'block', marginTop: 'var(--spacing-1)' } },
    'banner-description': { base: { fontSize: '13px', lineHeight: '20px' } },
    'dropdown-menu-section-heading': {
      base: { color: 'var(--color-text-primary)', fontSize: '14px', fontWeight: '600' },
    },
    // 메뉴에서 고른 항목은 동그라미 대신 오른쪽의 체크로 보인다.
    'dropdown-menu-radio': { base: { display: 'none' } },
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
    '--color-background-body': ['#fafbfc', '#0e0f11'],
    '--color-background-surface': ['#ffffff', '#141518'],
    '--color-background-card': ['#ffffff', '#141518'],
    '--color-background-popover': ['#ffffff', '#1a1c1f'],
    '--color-background-muted': ['#f7f8fa', '#1b1d21'],

    '--color-text-primary': ['#17181a', '#ededef'],
    '--color-text-secondary': ['#5f6169', '#a3a5ad'],
    '--color-text-accent': ['#006aff', '#8ab4f8'],
    '--color-icon-accent': ['#006aff', '#8ab4f8'],

    '--color-accent': ['#006aff', '#8ab4f8'],
    '--color-on-accent': ['#ffffff', '#0b1a33'],
    '--focus-outline-color': ['#006aff', '#8ab4f8'],

    '--color-border': ['#e8eaee', '#282a2f'],
    '--color-border-emphasized': ['#d0d3d9', '#3d4047'],

    '--color-background-gray': ['#eff1f4', '#282a2f'],
    '--color-text-gray': ['#4a4b52', '#c3c5cb'],
    '--color-text-green': ['#1c7a60', '#63c7a5'],
    '--color-text-yellow': ['#8a5a00', '#e5b84f'],
    '--color-info-muted': ['#eaf2ff', '#16243a'],
    '--color-warning-muted': ['#fff7e3', '#2a2414'],
    '--color-on-warning-muted': ['#6f4b00', '#e8c675'],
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
