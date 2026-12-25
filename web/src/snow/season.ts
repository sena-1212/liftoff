/** 12~2월인지. 달은 사용자 브라우저의 시간대로 본다. */
export const isWinter = (date: Date) => [11, 0, 1].includes(date.getMonth());
