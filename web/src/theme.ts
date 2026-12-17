import { defineTheme } from '@astryxdesign/core/theme';
import { neutralTheme } from '@astryxdesign/theme-neutral';

// 낮과 밤의 활주로. 밝은 화면은 낮 하늘, 어두운 화면은 밤하늘이다.
// 노랑(--lift-here)은 "지금 여기"에만 쓴다. 버튼, 링크, 상태색에 쓰면 그 뜻이 흐려진다.
const FONT =
  '"Pretendard Variable", Pretendard, "Apple SD Gothic Neo", "Malgun Gothic", system-ui, sans-serif';

export const liftoffTheme = defineTheme({
  name: 'liftoff',
  extends: neutralTheme,
  typography: {
    body: { family: 'Pretendard Variable', fallbacks: FONT },
    heading: { family: 'Pretendard Variable', fallbacks: FONT },
    scale: { base: 16, ratio: 1.2 },
  },
  components: {
    // 기본 설명 글자(13px)는 다른 본문보다 작아 읽기 어렵다.
    'banner-description': { base: { fontSize: '15px', lineHeight: '22px' } },
    // <dialog>는 바깥의 줄바꿈 설정을 물려받지 않아, 한국어가 낱말 중간에서 끊긴다.
    dialog: {
      base: {
        '--astryx-dialog-padding': '24px',
        wordBreak: 'keep-all',
        overflowWrap: 'anywhere',
      },
    },
    'alert-dialog-title': { base: { fontWeight: '700', letterSpacing: '-0.025em' } },
    'alert-dialog-description': { base: { display: 'block', marginTop: '8px' } },
    button: {
      base: { fontWeight: '600', letterSpacing: '-0.01em' },
      'variant:destructive': {
        backgroundColor: 'var(--color-error)',
        color: 'var(--color-on-error)',
      },
      'variant:secondary': {
        backgroundColor: 'var(--color-background-surface)',
        border: '1px solid var(--color-border-control)',
      },
    },
  },
  tokens: {
    '--color-background-body': ['#dcebf4', '#102436'],
    '--color-background-surface': ['#ffffff', '#183148'],
    '--color-background-card': ['#ffffff', '#183148'],
    '--color-background-popover': ['#ffffff', '#1d3a54'],
    '--color-background-muted': ['#edf5f9', '#132a3e'],
    '--color-background-inverted': ['#12293c', '#eaf3f9'],
    '--color-neutral': ['#12293c12', '#eaf3f91f'],
    '--color-overlay': ['#0a1c2b80', '#030a11b3'],
    '--color-overlay-hover': ['#12293c0d', '#eaf3f912'],
    '--color-overlay-pressed': ['#12293c1a', '#eaf3f921'],

    '--color-text-primary': ['#12293c', '#eaf3f9'],
    '--color-text-secondary': ['#3f5a6e', '#a9c0d1'],
    '--color-text-disabled': ['#7c93a4', '#64809a'],
    '--color-text-accent': ['#0b5cad', '#9ad1f7'],
    '--color-icon-primary': ['#12293c', '#eaf3f9'],
    '--color-icon-secondary': ['#3f5a6e', '#a9c0d1'],
    '--color-icon-accent': ['#0b5cad', '#9ad1f7'],

    '--color-accent': ['#12293c', '#eaf3f9'],
    '--color-accent-muted': ['#c9e0ee', '#264a68'],
    '--color-on-accent': ['#ffffff', '#12293c'],
    '--focus-outline-color': ['#0b5cad', '#9ad1f7'],

    '--color-border': ['#d3e2ec', '#2b4a63'],
    '--color-border-emphasized': ['#a9c2d2', '#45677f'],
    '--color-border-control': ['#708a9c', '#6f90a8'],
    '--color-skeleton': ['#d3e2ec', '#2b4a63'],
    '--color-shadow': ['#12293c1f', '#00000066'],

    '--color-background-gray': ['#dcebf4', '#2b4a63'],
    '--color-text-gray': ['#12293c', '#eaf3f9'],

    '--color-error': ['#b4232c', '#ff9a8f'],
    '--color-on-error': ['#ffffff', '#2b0a08'],
    '--color-error-muted': ['#ffe3df', '#4a2430'],
    '--color-text-error': ['#9c1b24', '#ffb4ab'],
    '--color-on-error-muted': ['#7d121a', '#ffcfc9'],
    '--color-icon-error': ['#b4232c', '#ffb4ab'],

    '--radius-inner': '6px',
    '--radius-element': '12px',
    '--radius-container': '20px',

    '--size-element-sm': '40px',
    '--size-element-md': '44px',
    '--size-element-lg': '54px',
  },
});
