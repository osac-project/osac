import * as React from 'react';
import {
  // eslint-disable-next-line no-restricted-imports
  Form,
  Grid,
  GridItem,
  globalWidthBreakpoints,
  gridItemSpanValueShape,
} from '@patternfly/react-core';

const widthToSpan = (width: number = 0): gridItemSpanValueShape => {
  if (width < globalWidthBreakpoints.sm) {
    return 12;
  }
  if (width < globalWidthBreakpoints.md) {
    return 10;
  }
  if (width < globalWidthBreakpoints.lg) {
    return 8;
  }
  return 12;
};

const useContainerWidth = () => {
  const ref = React.useRef<HTMLDivElement>(null);
  const [width, setWidth] = React.useState<number>(0);

  React.useLayoutEffect(() => {
    if (!ref.current) {
      return;
    }
    setWidth(ref.current.getBoundingClientRect().width);

    let rafId: number;
    const observer = new ResizeObserver((entries) => {
      rafId = requestAnimationFrame(() => {
        setWidth(entries[0].contentRect.width);
      });
    });
    observer.observe(ref.current);
    return () => {
      observer.disconnect();
      cancelAnimationFrame(rafId);
    };
  }, []);

  return [ref, width] as const;
};

const OsacForm = ({
  className,
  children,
  id,
  maxWidth,
  isResponsive = false,
}: React.PropsWithChildren<{
  className?: string;
  id?: string;
  maxWidth?: string;
  isResponsive?: boolean;
}>) => {
  const [ref, width] = useContainerWidth();

  return (
    <div ref={ref}>
      <Grid span={isResponsive ? widthToSpan(width) : 12}>
        <GridItem>
          <Form
            className={className}
            id={id}
            maxWidth={maxWidth}
            onSubmit={(ev) => {
              ev.preventDefault();
            }}
          >
            {children}
          </Form>
        </GridItem>
      </Grid>
    </div>
  );
};

export default OsacForm;
